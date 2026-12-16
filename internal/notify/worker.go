package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

// Default worker tuning. Backoff doubles from one minute per attempt, capped
// at two hours; a message is marked failed after eight attempts. A
// PermanentError from the mailer fails the row on its first attempt.
const (
	DefaultInterval    = 15 * time.Second
	DefaultMaxAttempts = 8
	batchSize          = 20
	sendTimeout        = 30 * time.Second
)

// Worker drains the email outbox: it claims due pending messages, sends them
// through the Mailer, and records the outcome with exponential backoff. It is
// designed for a single goroutine in a single process (the app's deployment
// model), so claiming needs no cross-process lock.
type Worker struct {
	store       *store.Store
	mailer      Mailer
	interval    time.Duration
	maxAttempts int
	now         func() time.Time
	logger      *slog.Logger
}

// NewWorker builds a Worker with default tuning. interval overrides the poll
// period when non-zero.
func NewWorker(st *store.Store, mailer Mailer, interval time.Duration, logger *slog.Logger) *Worker {
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Worker{
		store:       st,
		mailer:      mailer,
		interval:    interval,
		maxAttempts: DefaultMaxAttempts,
		now:         time.Now,
		logger:      logger,
	}
}

// Run polls the outbox until ctx is cancelled. It drains once immediately at
// startup so a backlog does not wait a full interval, and returns when the
// context ends. A send already in flight finishes on its own: it runs under a
// detached, time-bounded context so shutdown neither drops it nor hangs.
func (w *Worker) Run(ctx context.Context) {
	w.RunOnce(ctx)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// RunOnce claims and processes due messages once, returning how many it
// handled. It is exported so tests can drive the worker deterministically.
func (w *Worker) RunOnce(ctx context.Context) int {
	msgs, err := w.store.ClaimDueEmails(ctx, w.now(), batchSize)
	if err != nil {
		w.logger.Error("claim due emails", "error", err)
		return 0
	}
	for _, m := range msgs {
		w.process(ctx, m)
	}
	return len(msgs)
}

func (w *Worker) process(ctx context.Context, m store.QueuedEmail) {
	logOnly := w.mailer.LogOnly()

	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sendTimeout)
	defer cancel()
	err := w.mailer.Send(sendCtx, Message{
		To:       m.Recipient,
		Subject:  m.Subject,
		TextBody: m.BodyText,
		HTMLBody: m.BodyHTML,
	})
	if err == nil {
		mark := w.store.MarkEmailSent
		if logOnly {
			// LogMailer logged the message instead of delivering it; record
			// that so the row is visibly not sent.
			mark = w.store.MarkEmailSkipped
		}
		if err := mark(ctx, m.ID, w.now()); err != nil {
			w.logger.Error("mark email delivered", "id", m.ID, "error", err)
		}
		return
	}

	lastErr := truncateError(err.Error())
	var perm *PermanentError
	if m.Attempts >= w.maxAttempts || errors.As(err, &perm) {
		if serr := w.store.MarkEmailFailed(ctx, m.ID, lastErr); serr != nil {
			w.logger.Error("mark email failed", "id", m.ID, "error", serr)
		}
		w.logger.Error("email permanently failed", "id", m.ID, "recipient", m.Recipient,
			"attempts", m.Attempts, "last_error", lastErr)
		return
	}
	next := w.now().Add(backoff(m.Attempts))
	if serr := w.store.RescheduleEmail(ctx, m.ID, next, lastErr); serr != nil {
		w.logger.Error("reschedule email", "id", m.ID, "error", serr)
	}
	w.logger.Warn("email send failed; retrying later", "id", m.ID, "recipient", m.Recipient,
		"attempts", m.Attempts, "next_attempt_at", next.Format(time.RFC3339), "error", lastErr)
}

// backoff returns the delay after a failed attempt: 1 minute doubled per
// attempt, capped at two hours. attempts is the count recorded when the
// message was claimed (1 on the first try).
func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := time.Minute << (attempts - 1)
	if d > 2*time.Hour || d <= 0 { // guard shift overflow too
		return 2 * time.Hour
	}
	return d
}

// truncateError keeps last_error bounded so one verbose SMTP dump cannot
// bloat the outbox.
func truncateError(s string) string {
	const max = 500
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
