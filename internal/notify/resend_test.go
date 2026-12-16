package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/config"
)

// stubResend returns a mailer pointed at a server that answers with status
// and body, plus a pointer to the last decoded request payload.
func stubResend(t *testing.T, status int, respBody string) (*ResendMailer, *resendRequest) {
	t.Helper()
	var last resendRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/emails" {
			t.Errorf("request = %s %s, want POST /emails", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer re_test" {
			t.Errorf("Authorization = %q, want bearer token", got)
		}
		body, _ := io.ReadAll(r.Body)
		last = resendRequest{}
		if err := json.Unmarshal(body, &last); err != nil {
			t.Errorf("payload does not match request shape: %v", err)
		}
		w.WriteHeader(status)
		io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	m := NewResendMailer(config.ResendConfig{APIKey: "re_test", From: "Haunt <haunt@example.com>"})
	m.baseURL = srv.URL
	m.client = srv.Client()
	return m, &last
}

func TestResendSendSuccess(t *testing.T) {
	m, got := stubResend(t, http.StatusOK, `{"id":"email_1"}`)
	err := m.Send(context.Background(), Message{
		To: "guest@example.com", Subject: "Approved", TextBody: "plain text", HTMLBody: "<p>hi</p>",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got.From != "Haunt <haunt@example.com>" {
		t.Errorf("from = %q", got.From)
	}
	if len(got.To) != 1 || got.To[0] != "guest@example.com" {
		t.Errorf("to = %v", got.To)
	}
	if got.Subject != "Approved" || got.Text != "plain text" || got.HTML != "<p>hi</p>" {
		t.Errorf("payload = %+v", *got)
	}
}

func TestResendOmitsEmptyBodies(t *testing.T) {
	var raw map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &raw)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	m := NewResendMailer(config.ResendConfig{APIKey: "re_test", From: "Haunt <haunt@example.com>"})
	m.baseURL = srv.URL
	m.client = srv.Client()

	if err := m.Send(context.Background(), Message{To: "a@b.c", Subject: "s", TextBody: "only text"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, ok := raw["html"]; ok {
		t.Errorf("empty html should be omitted, payload keys: %v", keysOf(raw))
	}
}

func TestResendErrorClassification(t *testing.T) {
	tests := []struct {
		status  int
		perm    bool
		wantErr string
	}{
		{http.StatusOK, false, ""},
		{http.StatusCreated, false, ""},
		{http.StatusAccepted, false, ""},
		{http.StatusTooManyRequests, false, "429"},     // rate limit: retry
		{http.StatusInternalServerError, false, "500"}, // outage: retry
		{http.StatusUnauthorized, true, "401"},         // bad key: fail now
		{http.StatusUnprocessableEntity, true, "422"},  // invalid address: fail now
	}
	for _, tc := range tests {
		m, _ := stubResend(t, tc.status, `{"name":"bad_request","message":"nope"}`)
		err := m.Send(context.Background(), Message{To: "a@b.c", Subject: "s", TextBody: "t"})
		if tc.wantErr == "" {
			if err != nil {
				t.Fatalf("status %d: Send = %v, want nil", tc.status, err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("status %d: Send = nil, want error", tc.status)
		}
		if !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("status %d: err = %v, want containing %q", tc.status, err, tc.wantErr)
		}
		var perm *PermanentError
		if got := errors.As(err, &perm); got != tc.perm {
			t.Errorf("status %d: permanent = %v, want %v", tc.status, got, tc.perm)
		}
	}
}

func TestResendRejectsEmptyMessage(t *testing.T) {
	m, _ := stubResend(t, http.StatusOK, `{}`)
	err := m.Send(context.Background(), Message{To: "a@b.c", Subject: "s"})
	var perm *PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("empty message should be permanent, got %v", err)
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
