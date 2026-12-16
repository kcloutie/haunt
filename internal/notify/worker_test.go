package notify

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

// discardLogger keeps worker log noise out of test output.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "haunt.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func enqueue(t *testing.T, st *store.Store, recipient string) int64 {
	t.Helper()
	id, err := st.EnqueueEmail(context.Background(), store.OutboxMessage{
		Event:     "reservation.requested",
		Recipient: recipient,
		Subject:   "New reservation request: 2027-01-10 to 2027-01-12",
		BodyText:  "grace@example.com requested 2027-01-10 to 2027-01-12.",
		BodyHTML:  "<p>grace@example.com requested it.</p>",
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	return id
}

type rowState struct {
	status        string
	attempts      int
	lastError     string
	sentAt        string
	nextAttemptAt time.Time
}

func getRow(t *testing.T, st *store.Store, id int64) rowState {
	t.Helper()
	var r rowState
	var next string
	var sentAt sql.NullString
	err := st.DB().QueryRowContext(context.Background(),
		`SELECT status, attempts, last_error, sent_at, next_attempt_at FROM email_outbox WHERE id = ?`, id).
		Scan(&r.status, &r.attempts, &r.lastError, &sentAt, &next)
	if err != nil {
		t.Fatalf("read row %d: %v", id, err)
	}
	r.sentAt = sentAt.String
	parsed, err := time.Parse(time.RFC3339Nano, next)
	if err != nil {
		t.Fatalf("parse next_attempt_at %q: %v", next, err)
	}
	r.nextAttemptAt = parsed.UTC()
	return r
}

// fixedClock is a manually advanced clock; the worker reads time only through
// w.now, so tests control every timestamp and due check.
type fixedClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fixedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fixedClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// stubMailer records messages and can be told to fail.
type stubMailer struct {
	mu   sync.Mutex
	err  error
	sent []Message
}

func (m *stubMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *stubMailer) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *stubMailer) LogOnly() bool { return false }

func (m *stubMailer) sentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

func (m *stubMailer) lastSent() Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sent[len(m.sent)-1]
}

func newTestWorker(st *store.Store, mailer Mailer, clock *fixedClock) *Worker {
	w := NewWorker(st, mailer, time.Minute, discardLogger())
	w.now = clock.now
	return w
}

func TestWorkerSendsPending(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	id1, id2 := enqueue(t, st, "ada@example.com"), enqueue(t, st, "ops@example.com")

	clock := &fixedClock{t: time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC)}
	mailer := &stubMailer{}
	w := newTestWorker(st, mailer, clock)

	if n := w.RunOnce(ctx); n != 2 {
		t.Fatalf("RunOnce = %d, want 2", n)
	}
	if mailer.sentCount() != 2 {
		t.Fatalf("mailer sent %d, want 2", mailer.sentCount())
	}
	for _, id := range []int64{id1, id2} {
		r := getRow(t, st, id)
		if r.status != "sent" || r.attempts != 1 {
			t.Errorf("row %d = (%s, attempts %d), want (sent, 1)", id, r.status, r.attempts)
		}
		if r.sentAt == "" {
			t.Errorf("row %d: sent_at not recorded", id)
		}
	}
	msg := mailer.lastSent()
	if msg.To == "" || msg.Subject == "" || msg.TextBody == "" || msg.HTMLBody == "" {
		t.Errorf("message fields not populated: %+v", msg)
	}

	// Nothing left to do on the next tick.
	if n := w.RunOnce(ctx); n != 0 {
		t.Errorf("second RunOnce = %d, want 0", n)
	}
}

func TestWorkerBackoffGrows(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	id := enqueue(t, st, "ada@example.com")

	t0 := time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC)
	clock := &fixedClock{t: t0}
	mailer := &stubMailer{}
	mailer.setErr(errors.New("smtp 421 too many messages"))
	w := newTestWorker(st, mailer, clock)

	// Attempt 1 fails: rescheduled one minute out with the error recorded.
	if n := w.RunOnce(ctx); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	r := getRow(t, st, id)
	if r.status != "pending" || r.attempts != 1 {
		t.Fatalf("row = (%s, attempts %d), want (pending, 1)", r.status, r.attempts)
	}
	if !strings.Contains(r.lastError, "421") {
		t.Errorf("last_error = %q, want it to mention 421", r.lastError)
	}
	if want := t0.Add(time.Minute); !r.nextAttemptAt.Equal(want) {
		t.Errorf("next_attempt_at = %s, want %s", r.nextAttemptAt, want)
	}

	// Not due yet: the same tick claims nothing.
	if n := w.RunOnce(ctx); n != 0 {
		t.Fatalf("RunOnce before due = %d, want 0", n)
	}

	// Attempt 2 fails at t0+1m: next delay doubles to two minutes.
	clock.set(t0.Add(time.Minute))
	w.RunOnce(ctx)
	r = getRow(t, st, id)
	if want := t0.Add(time.Minute + 2*time.Minute); !r.nextAttemptAt.Equal(want) {
		t.Errorf("after attempt 2 next_attempt_at = %s, want %s", r.nextAttemptAt, want)
	}

	// Attempt 3 fails at t0+3m: next delay doubles to four minutes.
	clock.set(t0.Add(3 * time.Minute))
	w.RunOnce(ctx)
	r = getRow(t, st, id)
	if want := t0.Add(3*time.Minute + 4*time.Minute); !r.nextAttemptAt.Equal(want) {
		t.Errorf("after attempt 3 next_attempt_at = %s, want %s", r.nextAttemptAt, want)
	}

	// A recovered mailer sends on the next due attempt.
	mailer.setErr(nil)
	clock.set(t0.Add(7 * time.Minute))
	if n := w.RunOnce(ctx); n != 1 {
		t.Fatalf("recovery RunOnce = %d, want 1", n)
	}
	if r := getRow(t, st, id); r.status != "sent" || r.attempts != 4 {
		t.Errorf("recovered row = (%s, attempts %d), want (sent, 4)", r.status, r.attempts)
	}
	if r := getRow(t, st, id); r.lastError != "" {
		t.Errorf("last_error should clear on success, got %q", r.lastError)
	}
}

func TestWorkerMarksFailedAfterMaxAttempts(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	id := enqueue(t, st, "ada@example.com")

	t0 := time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC)
	clock := &fixedClock{t: t0}
	mailer := &stubMailer{}
	mailer.setErr(errors.New("smtp 550 relay denied"))
	w := newTestWorker(st, mailer, clock)

	// Each iteration jumps the clock far enough to be due regardless of the
	// current backoff step (the cap is two hours).
	for i := 1; i <= DefaultMaxAttempts; i++ {
		clock.set(t0.Add(time.Duration(i) * 3 * time.Hour))
		if n := w.RunOnce(ctx); n != 1 {
			t.Fatalf("attempt %d: RunOnce = %d, want 1", i, n)
		}
	}

	r := getRow(t, st, id)
	if r.status != "failed" {
		t.Errorf("status = %s, want failed", r.status)
	}
	if r.attempts != DefaultMaxAttempts {
		t.Errorf("attempts = %d, want %d", r.attempts, DefaultMaxAttempts)
	}
	if !strings.Contains(r.lastError, "550") {
		t.Errorf("last_error = %q, want it to mention 550", r.lastError)
	}

	// Failed rows are terminal: no further claims.
	clock.set(t0.Add(24 * time.Hour))
	if n := w.RunOnce(ctx); n != 0 {
		t.Errorf("RunOnce after failed = %d, want 0", n)
	}
}

func TestWorkerLogOnlyMarksSkipped(t *testing.T) {
	ctx := t.Context()
	st := openStore(t)
	id := enqueue(t, st, "ada@example.com")

	clock := &fixedClock{t: time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC)}
	w := newTestWorker(st, LogMailer{Logger: discardLogger()}, clock)

	if n := w.RunOnce(ctx); n != 1 {
		t.Fatalf("RunOnce = %d, want 1", n)
	}
	r := getRow(t, st, id)
	if r.status != "skipped" {
		t.Errorf("status = %s, want skipped", r.status)
	}
	if r.sentAt == "" {
		t.Error("sent_at should be recorded for skipped rows")
	}
}

// blockingMailer signals when a send starts and blocks until released, so the
// test can cancel mid-flight.
type blockingMailer struct {
	started  chan Message
	release  chan struct{}
	finished chan struct{}
}

func (m *blockingMailer) Send(_ context.Context, _ Message) error {
	m.started <- Message{To: "ada@example.com"}
	<-m.release
	close(m.finished)
	return nil
}

func (m *blockingMailer) LogOnly() bool { return false }

// TestWorkerCleanStopMidSend covers the shutdown contract: cancelling the
// context while a send is in flight lets that send finish (it runs on a
// detached context), and the row stays pending for the next process because
// its status update cannot use the cancelled context. Delivery is at-least-once.
func TestWorkerCleanStopMidSend(t *testing.T) {
	st := openStore(t)
	id := enqueue(t, st, "ada@example.com")

	clock := &fixedClock{t: time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC)}
	mailer := &blockingMailer{
		started:  make(chan Message, 1),
		release:  make(chan struct{}),
		finished: make(chan struct{}),
	}
	w := newTestWorker(st, mailer, clock)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()

	<-mailer.started // the send is in flight now
	cancel()         // shutdown begins while it is mid-send

	// Run must not return until the in-flight send completes.
	select {
	case <-done:
		t.Fatal("Run returned while a send was still in flight")
	case <-time.After(50 * time.Millisecond):
	}

	close(mailer.release) // the send finishes on its detached context
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after the send finished")
	}
	<-mailer.finished

	r := getRow(t, st, id)
	if r.status != "pending" || r.attempts != 1 {
		t.Errorf("row after stop = (%s, attempts %d), want (pending, 1) for the next process", r.status, r.attempts)
	}

	// The next process (fresh worker, live context) delivers it.
	w2 := newTestWorker(st, &stubMailer{}, clock)
	if n := w2.RunOnce(context.Background()); n != 1 {
		t.Fatalf("re-run RunOnce = %d, want 1", n)
	}
	if r := getRow(t, st, id); r.status != "sent" {
		t.Errorf("status after re-run = %s, want sent", r.status)
	}
}

func TestBackoffSchedule(t *testing.T) {
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{1, time.Minute},
		{2, 2 * time.Minute},
		{3, 4 * time.Minute},
		{7, 64 * time.Minute},
		{8, 2 * time.Hour}, // 128m capped
		{9, 2 * time.Hour},
	}
	for _, c := range cases {
		if got := backoff(c.attempts); got != c.want {
			t.Errorf("backoff(%d) = %s, want %s", c.attempts, got, c.want)
		}
	}
}

func TestTruncateError(t *testing.T) {
	long := strings.Repeat("x", 600)
	got := truncateError(long)
	if len(got) != 503 || !strings.HasSuffix(got, "...") {
		t.Errorf("truncateError(600 chars) = %d chars, want 503 ending in ...", len(got))
	}
	if short := truncateError("boom"); short != "boom" {
		t.Errorf("truncateError(short) = %q, want unchanged", short)
	}
}
