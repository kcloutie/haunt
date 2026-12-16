package notify

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/wneessen/go-mail"

	"github.com/kcloutier/haunt/internal/config"
)

// Message is one rendered email ready to send.
type Message struct {
	To       string
	Subject  string
	TextBody string
	HTMLBody string
}

// Mailer delivers email messages. Implementations must be safe for use by
// the single notification worker goroutine.
type Mailer interface {
	// Send delivers one message, returning an error if it was not accepted.
	Send(ctx context.Context, msg Message) error
	// LogOnly reports whether this mailer logs instead of sending. In that
	// mode the worker marks outbox rows "skipped" rather than "sent".
	LogOnly() bool
}

// PermanentError wraps a send failure that retrying cannot fix (rejected
// credentials, invalid address). The worker marks the row failed immediately
// instead of burning retries.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// NewMailer builds the configured Mailer: Resend when an API key is set,
// then SMTP when a host is set, else a log-only mailer so development
// environments record outbox rows without any email credentials.
func NewMailer(cfg *config.Config, logger *slog.Logger) (Mailer, error) {
	switch cfg.EmailProvider() {
	case "resend":
		return NewResendMailer(cfg.Resend), nil
	case "smtp":
		var opts []mail.Option
		switch cfg.SMTP.TLS {
		case "implicit":
			opts = append(opts, mail.WithSSL())
		case "starttls", "opportunistic":
			policy := mail.TLSMandatory
			if cfg.SMTP.TLS == "opportunistic" {
				policy = mail.TLSOpportunistic
			}
			opts = append(opts, mail.WithTLSPolicy(policy))
		default: // "starttls" is the validated default; be explicit anyway.
			opts = append(opts, mail.WithTLSPolicy(mail.TLSMandatory))
		}
		if cfg.SMTP.Username != "" {
			opts = append(opts,
				mail.WithSMTPAuth(mail.SMTPAuthPlain),
				mail.WithUsername(cfg.SMTP.Username),
				mail.WithPassword(cfg.SMTP.Password),
			)
		}
		return &SMTPMailer{host: cfg.SMTP.Host, opts: opts, from: cfg.SMTP.From}, nil
	default:
		return LogMailer{Logger: logger}, nil
	}
}

// SMTPMailer sends messages through an SMTP server via go-mail. Clients are
// created per send: the worker's low volume does not justify connection
// pooling, and a fresh client keeps one failed send from poisoning the next.
type SMTPMailer struct {
	host string
	opts []mail.Option
	from string
}

// NewSMTPMailer builds an SMTP mailer directly, bypassing config. It exists
// for tests and tools that hold credentials outside the app config.
func NewSMTPMailer(host string, from string, opts ...mail.Option) *SMTPMailer {
	return &SMTPMailer{host: host, opts: opts, from: from}
}

func (m *SMTPMailer) Send(ctx context.Context, msg Message) error {
	mailMsg := mail.NewMsg()
	if err := mailMsg.From(m.from); err != nil {
		return fmt.Errorf("invalid from address %q: %w", m.from, err)
	}
	if err := mailMsg.To(msg.To); err != nil {
		return fmt.Errorf("invalid recipient %q: %w", msg.To, err)
	}
	mailMsg.Subject(msg.Subject)
	mailMsg.SetBodyString(mail.TypeTextPlain, msg.TextBody)
	if msg.HTMLBody != "" {
		mailMsg.AddAlternativeString(mail.TypeTextHTML, msg.HTMLBody)
	}
	client, err := mail.NewClient(m.host, m.opts...)
	if err != nil {
		return fmt.Errorf("create SMTP client: %w", err)
	}
	defer func() { _ = client.Close() }()
	return client.DialAndSendWithContext(ctx, mailMsg)
}

func (m *SMTPMailer) LogOnly() bool { return false }

// LogMailer logs messages instead of sending them. It backs development
// environments without SMTP credentials; the worker marks those rows
// "skipped" so they are visibly not delivered.
type LogMailer struct {
	Logger *slog.Logger
}

func (m LogMailer) Send(_ context.Context, msg Message) error {
	m.Logger.Info("email logged instead of sent",
		"to", msg.To, "subject", msg.Subject, "body", msg.TextBody)
	return nil
}

func (m LogMailer) LogOnly() bool { return true }
