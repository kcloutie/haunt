package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/config"
)

// defaultResendBaseURL is the Resend API endpoint; tests point it at a stub.
const defaultResendBaseURL = "https://api.resend.com"

// resendTimeout bounds one API request. The worker's send context already
// caps total time; this keeps a hung connection from consuming it entirely.
const resendTimeout = 20 * time.Second

// ResendMailer sends messages through the Resend HTTPS API, the production
// transport (see local/hosting-info.md). One POST per message; no connection
// pooling is needed at the worker's volume.
type ResendMailer struct {
	apiKey  string
	from    string
	baseURL string
	client  *http.Client
}

// NewResendMailer builds a Resend mailer from config.
func NewResendMailer(cfg config.ResendConfig) *ResendMailer {
	return &ResendMailer{
		apiKey:  cfg.APIKey,
		from:    cfg.From,
		baseURL: defaultResendBaseURL,
		client:  &http.Client{Timeout: resendTimeout},
	}
}

// resendRequest is the POST /emails body. Resend treats text and html as
// alternatives of one message; empty fields are omitted.
type resendRequest struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	Text    string   `json:"text,omitempty"`
	HTML    string   `json:"html,omitempty"`
}

func (m *ResendMailer) Send(ctx context.Context, msg Message) error {
	if msg.TextBody == "" && msg.HTMLBody == "" {
		return &PermanentError{Err: fmt.Errorf("message to %s has no body", msg.To)}
	}
	payload, err := json.Marshal(resendRequest{
		From:    m.from,
		To:      []string{msg.To},
		Subject: msg.Subject,
		Text:    msg.TextBody,
		HTML:    msg.HTMLBody,
	})
	if err != nil {
		return fmt.Errorf("encode resend request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/emails", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build resend request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.apiKey)

	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("resend request: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read resend response: %w", err)
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		// Rate limit or provider outage: retryable, keep the row pending.
		return fmt.Errorf("resend %s: %s", resp.Status, truncateError(string(body)))
	default:
		// 4xx other than 429 (bad key, invalid address, unverified domain):
		// retrying cannot help, so fail the row now.
		return &PermanentError{Err: fmt.Errorf("resend %s: %s", resp.Status, truncateError(string(body)))}
	}
}

func (m *ResendMailer) LogOnly() bool { return false }
