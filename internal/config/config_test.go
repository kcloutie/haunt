package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type env map[string]string

func (e env) Get(k string) string { return e[k] }

func TestLoadDevDefaults(t *testing.T) {
	cfg, err := Load(env{"HAUNT_DEV": "1"}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:8080" {
		t.Errorf("Addr = %q, want dev default pinned to loopback", cfg.Addr)
	}
	if cfg.DBPath != "./haunt.db" {
		t.Errorf("DBPath = %q, want ./haunt.db", cfg.DBPath)
	}
	if !cfg.Dev {
		t.Error("Dev = false, want true")
	}
	if !strings.HasPrefix(cfg.PublicURL, "http://localhost:") {
		t.Errorf("PublicURL = %q, want localhost default in dev", cfg.PublicURL)
	}
	if cfg.NotifyInterval <= 0 {
		t.Errorf("NotifyInterval = %v, want positive default", cfg.NotifyInterval)
	}
	if cfg.SessionTTL != 14*24*time.Hour {
		t.Errorf("SessionTTL = %v, want 336h default", cfg.SessionTTL)
	}
	if cfg.SessionSecret != "" {
		t.Errorf("SessionSecret = %q, want empty in dev (ephemeral at boot)", cfg.SessionSecret)
	}
}

func TestSessionConfig(t *testing.T) {
	cfg, err := Load(env{
		"HAUNT_PUBLIC_URL":     "https://h.example",
		"HAUNT_SESSION_SECRET": "s3cr3t-value-long-enough",
		"HAUNT_SESSION_TTL":    "24h",
	}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.SessionSecret != "s3cr3t-value-long-enough" {
		t.Errorf("SessionSecret = %q", cfg.SessionSecret)
	}
	if cfg.SessionTTL != 24*time.Hour {
		t.Errorf("SessionTTL = %v, want 24h", cfg.SessionTTL)
	}

	if _, err := Load(env{"HAUNT_PUBLIC_URL": "https://h.example"}, Overrides{}); err == nil ||
		!strings.Contains(err.Error(), "session secret") {
		t.Fatalf("prod without session secret: err = %v, want mention of session secret", err)
	}
	if _, err := Load(env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_SESSION_SECRET": "short"}, Overrides{}); err == nil ||
		!strings.Contains(err.Error(), "session secret") {
		t.Fatalf("short session secret: err = %v, want length complaint", err)
	}
	if _, err := Load(env{"HAUNT_DEV": "1", "HAUNT_SESSION_TTL": "forever"}, Overrides{}); err == nil ||
		!strings.Contains(err.Error(), "session ttl") {
		t.Fatalf("bad ttl: err = %v, want mention of session ttl", err)
	}
	if _, err := Load(env{"HAUNT_DEV": "1", "HAUNT_SESSION_TTL": "-5m"}, Overrides{}); err == nil ||
		!strings.Contains(err.Error(), "session ttl") {
		t.Fatalf("negative ttl: err = %v, want complaint", err)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     env
		wantErr string
	}{
		{
			name:    "prod requires public url",
			env:     env{},
			wantErr: "public_url",
		},
		{
			name:    "smtp host without from",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_SMTP_HOST": "smtp.example"},
			wantErr: "from-address",
		},
		{
			name:    "provider id without secret",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_GOOGLE_CLIENT_ID": "gid"},
			wantErr: "google client secret",
		},
		{
			name:    "facebook without secret",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_FACEBOOK_CLIENT_ID": "fid"},
			wantErr: "facebook client secret",
		},
		{
			name:    "entra without tenant",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_ENTRA_CLIENT_ID": "eid", "HAUNT_ENTRA_CLIENT_SECRET": "esecret"},
			wantErr: "entra tenant",
		},
		{
			name:    "bad smtp tls mode",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_SMTP_HOST": "smtp.example", "HAUNT_SMTP_FROM": "a@b.c", "HAUNT_SMTP_TLS": "magic"},
			wantErr: "smtp tls mode",
		},
		{
			name:    "bad notify interval",
			env:     env{"HAUNT_DEV": "1", "HAUNT_NOTIFY_INTERVAL": "soon"},
			wantErr: "notify interval",
		},
		{
			name:    "resend key without from",
			env:     env{"HAUNT_PUBLIC_URL": "https://h.example", "HAUNT_RESEND_API_KEY": "re_x"},
			wantErr: "resend from-address",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(tc.env, Overrides{})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadFacebookProviderEnv(t *testing.T) {
	cfg, err := Load(env{
		"HAUNT_DEV":                    "1",
		"HAUNT_FACEBOOK_CLIENT_ID":     "fid",
		"HAUNT_FACEBOOK_CLIENT_SECRET": "fsecret",
	}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Facebook.ClientID != "fid" || cfg.Facebook.ClientSecret != "fsecret" {
		t.Errorf("facebook = %+v, want fid/fsecret", cfg.Facebook)
	}
	if !cfg.Facebook.Enabled() {
		t.Error("Facebook.Enabled() = false, want true when client id is set")
	}

	unconfigured, err := Load(env{"HAUNT_DEV": "1"}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if unconfigured.Facebook.Enabled() {
		t.Error("Facebook.Enabled() = true, want false when unconfigured")
	}
}

func TestEmailProviderSelection(t *testing.T) {
	tests := []struct {
		name string
		env  env
		want string
	}{
		{"nothing configured is log-only", env{"HAUNT_DEV": "1"}, ""},
		{"smtp host selects smtp", env{"HAUNT_DEV": "1", "HAUNT_SMTP_HOST": "smtp.example", "HAUNT_SMTP_FROM": "a@b.c"}, "smtp"},
		{"resend key selects resend", env{"HAUNT_DEV": "1", "HAUNT_RESEND_API_KEY": "re_x", "HAUNT_RESEND_FROM": "x@example.com"}, "resend"},
		{"resend wins over smtp", env{
			"HAUNT_DEV": "1", "HAUNT_SMTP_HOST": "smtp.example", "HAUNT_SMTP_FROM": "a@b.c",
			"HAUNT_RESEND_API_KEY": "re_x", "HAUNT_RESEND_FROM": "x@example.com",
		}, "resend"},
		{"bare RESEND_API_KEY is honored", env{"HAUNT_DEV": "1", "RESEND_API_KEY": "re_y", "HAUNT_RESEND_FROM": "x@example.com"}, "resend"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(tc.env, Overrides{})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.EmailProvider(); got != tc.want {
				t.Errorf("EmailProvider() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDevLoopbackGuard(t *testing.T) {
	if _, err := Load(env{"HAUNT_DEV": "1"}, Overrides{Addr: "0.0.0.0:8080"}); err == nil {
		t.Fatal("dev on non-loopback addr should fail")
	}
	if _, err := Load(env{"HAUNT_DEV": "1", "HAUNT_DEV_ALLOW_INSECURE": "1"}, Overrides{Addr: "0.0.0.0:8080"}); err != nil {
		t.Fatalf("dev with insecure opt-out should pass: %v", err)
	}
	for _, addr := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
		if _, err := Load(env{"HAUNT_DEV": "1"}, Overrides{Addr: addr}); err != nil {
			t.Errorf("addr %s should be loopback-allowed: %v", addr, err)
		}
	}
}

func TestAdminsNormalized(t *testing.T) {
	cfg, err := Load(env{"HAUNT_DEV": "1", "HAUNT_ADMINS": " Alice@X.com , bob@x.com,ALICE@x.com,"}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"alice@x.com", "bob@x.com"}
	if len(cfg.Admins) != len(want) {
		t.Fatalf("Admins = %v, want %v", cfg.Admins, want)
	}
	for i := range want {
		if cfg.Admins[i] != want[i] {
			t.Errorf("Admins[%d] = %q, want %q", i, cfg.Admins[i], want[i])
		}
	}
}

func TestIsAdmin(t *testing.T) {
	cfg, err := Load(env{"HAUNT_DEV": "1", "HAUNT_ADMINS": "root@example.com"}, Overrides{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.IsAdmin("ROOT@example.com") {
		t.Error("IsAdmin should match case-insensitively")
	}
	if cfg.IsAdmin("other@example.com") {
		t.Error("IsAdmin should not match unlisted email")
	}
	if cfg.IsAdmin("") {
		t.Error("IsAdmin should reject empty email")
	}
}

func TestConfigFileAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "haunt.yaml")
	yamlDoc := "" +
		"public_url: https://from-file.example\n" +
		"session_secret: from-file-secret\n" +
		"admins:\n" +
		"  - file-admin@example.com\n" +
		"smtp:\n" +
		"  host: smtp.from-file.example\n" +
		"  from: notify@from-file.example\n"
	if err := os.WriteFile(file, []byte(yamlDoc), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(env{}, Overrides{ConfigFile: file})
	if err != nil {
		t.Fatalf("Load from file: %v", err)
	}
	if cfg.PublicURL != "https://from-file.example" {
		t.Errorf("PublicURL = %q, want file value", cfg.PublicURL)
	}
	if cfg.SessionSecret != "from-file-secret" {
		t.Errorf("SessionSecret = %q, want file value", cfg.SessionSecret)
	}
	if len(cfg.Admins) != 1 || cfg.Admins[0] != "file-admin@example.com" {
		t.Errorf("Admins = %v, want file value", cfg.Admins)
	}
	if cfg.SMTP.Host != "smtp.from-file.example" {
		t.Errorf("SMTP.Host = %q, want file value", cfg.SMTP.Host)
	}

	// Env overrides the file.
	cfg, err = Load(env{"HAUNT_PUBLIC_URL": "https://from-env.example"}, Overrides{ConfigFile: file})
	if err != nil {
		t.Fatalf("Load with env override: %v", err)
	}
	if cfg.PublicURL != "https://from-env.example" {
		t.Errorf("PublicURL = %q, want env override", cfg.PublicURL)
	}

	// Flags override everything.
	cfg, err = Load(env{"HAUNT_PUBLIC_URL": "https://from-env.example"}, Overrides{ConfigFile: file, Addr: "127.0.0.1:9999"})
	if err != nil {
		t.Fatalf("Load with addr override: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9999" {
		t.Errorf("Addr = %q, want flag override", cfg.Addr)
	}
}
