// Package config loads runtime settings from (lowest to highest precedence)
// a YAML file, environment variables, and CLI flag overrides, then validates
// them fail-fast at boot.
package config

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Lookup resolves an environment variable, empty string when unset.
type Lookup interface {
	Get(key string) string
}

// OsEnv reads the real process environment.
type OsEnv struct{}

func (OsEnv) Get(key string) string { return os.Getenv(key) }

// Overrides carries CLI flag values; empty fields fall through to env/file.
type Overrides struct {
	Addr       string
	DBPath     string
	ConfigFile string
	Dev        bool
}

// SMTPConfig describes SMTP mail delivery. An empty Host disables the SMTP
// transport (see EmailProvider for how the active transport is chosen).
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	TLS      string // implicit | starttls | opportunistic
}

// Enabled reports whether real SMTP delivery is configured.
func (s SMTPConfig) Enabled() bool { return s.Host != "" }

// ResendConfig describes delivery through the Resend HTTPS API, the
// production transport (see local/hosting-info.md). An empty APIKey disables
// it. The From address must use a domain verified in the Resend account.
type ResendConfig struct {
	APIKey string
	From   string
}

// Enabled reports whether Resend delivery is configured.
func (r ResendConfig) Enabled() bool { return r.APIKey != "" }

// ProviderConfig holds one OAuth provider's credentials.
type ProviderConfig struct {
	ClientID     string
	ClientSecret string
	Tenant       string // Entra only
}

// Enabled reports whether the provider is configured.
func (p ProviderConfig) Enabled() bool { return p.ClientID != "" }

// Config is the validated runtime configuration.
type Config struct {
	Addr           string
	DBPath         string
	TZName         string
	PublicURL      string
	Dev            bool
	Admins         []string // normalized lowercase, deduplicated
	NotifyInterval time.Duration
	SessionTTL     time.Duration
	SessionSecret  string // HMAC seed for OAuth state; env/file, required outside dev
	LogLevel       string // debug | info | warn | error

	Resend   ResendConfig
	SMTP     SMTPConfig
	Google   ProviderConfig
	Entra    ProviderConfig
	GitHub   ProviderConfig
	Facebook ProviderConfig
}

// EmailProvider reports the active outbound mail transport: "resend" when an
// API key is set, else "smtp" when a host is set, else "" for log-only mode
// (render to server log, mark outbox rows skipped). Resend wins when both are
// configured so a leftover SMTP host cannot silently shadow production keys.
func (c *Config) EmailProvider() string {
	switch {
	case c.Resend.Enabled():
		return "resend"
	case c.SMTP.Enabled():
		return "smtp"
	default:
		return ""
	}
}

// Location resolves TZName; Load validates it parses.
func (c *Config) Location() *time.Location {
	loc, err := time.LoadLocation(c.TZName)
	if err != nil {
		return time.Local
	}
	return loc
}

// IsAdmin reports whether email is on the config admin allowlist. Matching is
// exact (case-insensitive); no domain suffixes. The list grants admin on login
// and never revokes it (see build plan, Product Rules 6).
func (c *Config) IsAdmin(email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	for _, a := range c.Admins {
		if a == email {
			return true
		}
	}
	return false
}

type fileSMTP struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	From     string `yaml:"from"`
	TLS      string `yaml:"tls"`
}

type fileResend struct {
	APIKey string `yaml:"api_key"`
	From   string `yaml:"from"`
}

type fileProvider struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	Tenant       string `yaml:"tenant"`
}

type fileConfig struct {
	Addr           string     `yaml:"addr"`
	DBPath         string     `yaml:"db_path"`
	TZ             string     `yaml:"tz"`
	PublicURL      string     `yaml:"public_url"`
	Dev            bool       `yaml:"dev"`
	Admins         []string   `yaml:"admins"`
	SessionSecret  string     `yaml:"session_secret"`
	SessionTTL     string     `yaml:"session_ttl"`
	NotifyInterval string     `yaml:"notify_interval"`
	LogLevel       string     `yaml:"log_level"`
	SMTP           fileSMTP   `yaml:"smtp"`
	Resend         fileResend `yaml:"resend"`
	OAuth          struct {
		Google   fileProvider `yaml:"google"`
		Entra    fileProvider `yaml:"entra"`
		GitHub   fileProvider `yaml:"github"`
		Facebook fileProvider `yaml:"facebook"`
	} `yaml:"oauth"`
}

// Load merges file, env, and overrides into a validated Config. It returns an
// error describing the first invalid or inconsistent setting.
func Load(env Lookup, ov Overrides) (*Config, error) {
	c := &Config{
		Addr:           ":8080",
		DBPath:         "./haunt.db",
		TZName:         "Local",
		NotifyInterval: 15 * time.Second,
		SessionTTL:     14 * 24 * time.Hour,
		LogLevel:       "info",
	}

	if ov.ConfigFile != "" {
		raw, err := os.ReadFile(ov.ConfigFile)
		if err != nil {
			return nil, fmt.Errorf("read config file: %w", err)
		}
		var f fileConfig
		if err := yaml.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("parse config file: %w", err)
		}
		c.Addr = firstNonEmpty(f.Addr, c.Addr)
		c.DBPath = firstNonEmpty(f.DBPath, c.DBPath)
		c.TZName = firstNonEmpty(f.TZ, c.TZName)
		c.PublicURL = f.PublicURL
		c.Dev = f.Dev
		c.Admins = f.Admins
		c.SessionSecret = f.SessionSecret
		if f.SessionTTL != "" {
			d, err := time.ParseDuration(f.SessionTTL)
			if err != nil {
				return nil, fmt.Errorf("parse session ttl %q: %w", f.SessionTTL, err)
			}
			c.SessionTTL = d
		}
		if f.NotifyInterval != "" {
			d, err := time.ParseDuration(f.NotifyInterval)
			if err != nil {
				return nil, fmt.Errorf("parse notify interval %q: %w", f.NotifyInterval, err)
			}
			c.NotifyInterval = d
		}
		c.LogLevel = firstNonEmpty(f.LogLevel, c.LogLevel)
		c.SMTP = SMTPConfig{Host: f.SMTP.Host, Port: f.SMTP.Port, Username: f.SMTP.Username,
			Password: f.SMTP.Password, From: f.SMTP.From, TLS: f.SMTP.TLS}
		c.Resend = ResendConfig{APIKey: f.Resend.APIKey, From: f.Resend.From}
		c.Google = ProviderConfig{ClientID: f.OAuth.Google.ClientID, ClientSecret: f.OAuth.Google.ClientSecret}
		c.Entra = ProviderConfig{ClientID: f.OAuth.Entra.ClientID, ClientSecret: f.OAuth.Entra.ClientSecret, Tenant: f.OAuth.Entra.Tenant}
		c.GitHub = ProviderConfig{ClientID: f.OAuth.GitHub.ClientID, ClientSecret: f.OAuth.GitHub.ClientSecret}
		c.Facebook = ProviderConfig{ClientID: f.OAuth.Facebook.ClientID, ClientSecret: f.OAuth.Facebook.ClientSecret}
	}

	// Environment overrides the file. Secrets are env-only by convention but
	// accepted from either source.
	c.Addr = firstNonEmpty(env.Get("HAUNT_ADDR"), c.Addr)
	c.DBPath = firstNonEmpty(env.Get("HAUNT_DB"), c.DBPath)
	c.TZName = firstNonEmpty(env.Get("HAUNT_TZ"), c.TZName)
	c.PublicURL = firstNonEmpty(env.Get("HAUNT_PUBLIC_URL"), c.PublicURL)
	if envBool(env, "HAUNT_DEV") {
		c.Dev = true
	}
	if v := env.Get("HAUNT_ADMINS"); v != "" {
		c.Admins = append(c.Admins, strings.Split(v, ",")...)
	}
	c.SessionSecret = firstNonEmpty(env.Get("HAUNT_SESSION_SECRET"), c.SessionSecret)
	if v := env.Get("HAUNT_SESSION_TTL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("parse session ttl %q: %w", v, err)
		}
		c.SessionTTL = d
	}
	if v := env.Get("HAUNT_NOTIFY_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("parse notify interval %q: %w", v, err)
		}
		c.NotifyInterval = d
	}
	c.LogLevel = firstNonEmpty(env.Get("HAUNT_LOG_LEVEL"), c.LogLevel)

	c.SMTP.Host = firstNonEmpty(env.Get("HAUNT_SMTP_HOST"), c.SMTP.Host)
	c.SMTP.Port = firstNonZero(envInt(env, "HAUNT_SMTP_PORT"), c.SMTP.Port)
	c.SMTP.Username = firstNonEmpty(env.Get("HAUNT_SMTP_USERNAME"), c.SMTP.Username)
	c.SMTP.Password = firstNonEmpty(env.Get("HAUNT_SMTP_PASSWORD"), c.SMTP.Password)
	c.SMTP.From = firstNonEmpty(env.Get("HAUNT_SMTP_FROM"), c.SMTP.From)
	c.SMTP.TLS = firstNonEmpty(env.Get("HAUNT_SMTP_TLS"), c.SMTP.TLS)

	// RESEND_API_KEY is Resend's own convention (and what the Fly secrets in
	// local/hosting-info.md set); HAUNT_RESEND_API_KEY keeps our prefix.
	c.Resend.APIKey = firstNonEmpty(env.Get("HAUNT_RESEND_API_KEY"), env.Get("RESEND_API_KEY"), c.Resend.APIKey)
	c.Resend.From = firstNonEmpty(env.Get("HAUNT_RESEND_FROM"), c.Resend.From)

	c.Google.ClientID = firstNonEmpty(env.Get("HAUNT_GOOGLE_CLIENT_ID"), c.Google.ClientID)
	c.Google.ClientSecret = firstNonEmpty(env.Get("HAUNT_GOOGLE_CLIENT_SECRET"), c.Google.ClientSecret)
	c.Entra.ClientID = firstNonEmpty(env.Get("HAUNT_ENTRA_CLIENT_ID"), c.Entra.ClientID)
	c.Entra.ClientSecret = firstNonEmpty(env.Get("HAUNT_ENTRA_CLIENT_SECRET"), c.Entra.ClientSecret)
	c.Entra.Tenant = firstNonEmpty(env.Get("HAUNT_ENTRA_TENANT"), c.Entra.Tenant)
	c.GitHub.ClientID = firstNonEmpty(env.Get("HAUNT_GITHUB_CLIENT_ID"), c.GitHub.ClientID)
	c.GitHub.ClientSecret = firstNonEmpty(env.Get("HAUNT_GITHUB_CLIENT_SECRET"), c.GitHub.ClientSecret)
	c.Facebook.ClientID = firstNonEmpty(env.Get("HAUNT_FACEBOOK_CLIENT_ID"), c.Facebook.ClientID)
	c.Facebook.ClientSecret = firstNonEmpty(env.Get("HAUNT_FACEBOOK_CLIENT_SECRET"), c.Facebook.ClientSecret)

	// Flags override everything.
	if ov.Addr != "" {
		c.Addr = ov.Addr
	}
	if ov.DBPath != "" {
		c.DBPath = ov.DBPath
	}
	if ov.Dev {
		c.Dev = true
	}

	c.Admins = normalizeAdmins(c.Admins)
	if err := c.validate(env); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate(env Lookup) error {
	if _, err := time.LoadLocation(c.TZName); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", c.TZName, err)
	}

	if c.Resend.Enabled() && c.Resend.From == "" {
		return fmt.Errorf("resend from-address required when api key is set (must use a verified domain)")
	}

	if c.SMTP.Host != "" {
		if c.SMTP.From == "" {
			return fmt.Errorf("smtp from-address required when smtp host is set")
		}
		if c.SMTP.Port == 0 {
			c.SMTP.Port = 587
		}
		switch c.SMTP.TLS {
		case "":
			c.SMTP.TLS = "starttls"
		case "implicit", "starttls", "opportunistic":
		default:
			return fmt.Errorf("invalid smtp tls mode %q (want implicit, starttls, or opportunistic)", c.SMTP.TLS)
		}
	}

	for _, p := range []struct {
		name string
		cfg  ProviderConfig
	}{
		{"google", c.Google}, {"github", c.GitHub}, {"entra", c.Entra}, {"facebook", c.Facebook},
	} {
		if p.cfg.ClientID != "" && p.cfg.ClientSecret == "" {
			return fmt.Errorf("%s client secret required when %s client id is set", p.name, p.name)
		}
		if p.cfg.ClientID != "" && p.name == "entra" && p.cfg.Tenant == "" {
			return fmt.Errorf("entra tenant required when entra client id is set")
		}
	}

	if c.PublicURL == "" {
		if !c.Dev {
			return fmt.Errorf("public_url required outside dev mode (used in email links)")
		}
		c.PublicURL = "http://localhost" + c.portSuffix()
	}

	// Dev mode pins an unset host (":8080" binds all interfaces) to loopback.
	if c.Dev {
		if host, port, err := net.SplitHostPort(c.Addr); err == nil && host == "" {
			c.Addr = "127.0.0.1:" + port
		}
	}

	if c.Dev && !isLoopbackAddr(c.Addr) && !envBool(env, "HAUNT_DEV_ALLOW_INSECURE") {
		return fmt.Errorf("dev mode refuses non-loopback addr %q; bind loopback or set HAUNT_DEV_ALLOW_INSECURE=1", c.Addr)
	}

	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("invalid log level %q (want debug, info, warn, or error)", c.LogLevel)
	}

	if c.SessionTTL <= 0 {
		return fmt.Errorf("session ttl must be positive, got %v", c.SessionTTL)
	}
	// Outside dev mode the OAuth state HMAC must verify across restarts (and
	// match across instances), so a stable secret is required. Dev mode leaves
	// it empty and the server mints an ephemeral one at boot; pending logins
	// then do not survive a restart.
	if !c.Dev && len(c.SessionSecret) < 16 {
		return fmt.Errorf("session secret of at least 16 characters required outside dev mode (HAUNT_SESSION_SECRET)")
	}
	return nil
}

func (c *Config) portSuffix() string {
	if _, port, err := net.SplitHostPort(c.Addr); err == nil && port != "" {
		return ":" + port
	}
	return ":8080"
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeAdmins(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range in {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

func envBool(env Lookup, key string) bool {
	switch strings.ToLower(env.Get(key)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func envInt(env Lookup, key string) int {
	v := env.Get(key)
	if v == "" {
		return 0
	}
	var n int
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}
