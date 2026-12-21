// Command haunt is the cottage reservation app: a single binary serving the
// web UI, JSON API, and admin CLI subcommands.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	_ "net/http/pprof" // dev-mode profiling on loopback only (servePprof)
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/httpapi"
	"github.com/kcloutier/haunt/internal/notify"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// version is overridden at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "haunt:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return serve(rest)
	case "seed":
		return seed(rest)
	case "admin":
		return admin(rest)
	case "notify":
		return runNotify(rest)
	case "backup":
		return backup(rest)
	case "version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		return usage()
	default:
		return fmt.Errorf("unknown command %q (subcommands land with later build steps)", cmd)
	}
}

func usage() error {
	fmt.Fprint(os.Stderr, `haunt - cottage reservation app

usage: haunt <command> [flags]

commands:
  serve     run the web server (health at /healthz)
  seed      write demo users and reservations (refuses unless --force when data exists)
  admin     promote|demote <email>: role grants from the CLI (audited, NULL actor)
  notify    test <email>: send a real test message via the configured email transport (dev-mode flags)
  backup    snapshot the database to a new file via VACUUM INTO (--to PATH)
  version   print version

The schema migrates automatically on every command that opens the database.
See docs/build-plan.md for architecture and README.md for setup.
`)
	return nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	ov, err := registerCommonFlags(fs, args)
	if err != nil {
		return err
	}

	cfg, err := config.Load(config.OsEnv{}, *ov)
	if err != nil {
		return err
	}
	setupLogging(cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	if err := st.Migrate(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	deps, err := buildDeps(cfg, st)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}
	if cfg.Dev {
		slog.Warn("DEV MODE: loopback bind, dev login at /login/dev, non-Secure cookies; never expose this listener")
		go servePprof(ctx)
	}
	slog.Info("haunt serving", "addr", ln.Addr().String(), "dev", cfg.Dev, "version", version)

	mailer, err := notify.NewMailer(cfg, slog.Default())
	if err != nil {
		return fmt.Errorf("build mailer: %w", err)
	}
	switch cfg.EmailProvider() {
	case "":
		slog.Info("email not configured; queued emails are logged and marked skipped")
	case "resend":
		slog.Info("email via Resend API", "from", cfg.Resend.From)
	default:
		slog.Info("email via SMTP", "host", cfg.SMTP.Host, "from", cfg.SMTP.From)
	}
	worker := notify.NewWorker(st, mailer, cfg.NotifyInterval, slog.Default())
	workerCtx, cancelWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		worker.Run(workerCtx)
	}()

	serveErr := httpapi.Serve(ctx, deps, ln)
	cancelWorker()
	<-workerDone // an in-flight send finishes on its detached context first
	return serveErr
}

// servePprof exposes net/http/pprof on loopback in dev mode only. It shares
// the process context so shutdown drains it with everything else.
func servePprof(ctx context.Context) {
	srv := &http.Server{Addr: "127.0.0.1:6060", Handler: nil}
	go func() {
		slog.Info("dev pprof listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("pprof listener", "err", err)
		}
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

// seed writes demo data (users, reservations covering every status plus
// overlaps). It refuses a database that already has reservations unless
// --force is set.
func seed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	force := fs.Bool("force", false, "seed even when reservations already exist")
	ov, err := registerCommonFlags(fs, args)
	if err != nil {
		return err
	}
	// Seeding is a demo-data convenience and never serves traffic, so it runs
	// with dev-mode validation (no public_url or session secret required).
	ov.Dev = true

	cfg, err := config.Load(config.OsEnv{}, *ov)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	if err := st.Migrate(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	sum, err := st.SeedDemo(context.Background(), cfg.Admins, time.Now(), cfg.Location(), *force)
	if err != nil {
		return err
	}
	fmt.Printf("seeded %d admins, %d users, %d reservations into %s\n",
		sum.Admins, sum.Users, sum.Reservations, cfg.DBPath)
	return nil
}

// admin grants or revokes the admin role from the CLI (build plan, CLI
// section). It runs as a system actor: audit rows carry a NULL actor_id. The
// service enforces the same guards as the UI (config-managed and last-admin
// demotions are refused). promote creates the user when absent.
func admin(args []string) error {
	if len(args) == 0 || args[0] != "promote" && args[0] != "demote" {
		return fmt.Errorf("usage: haunt admin promote|demote <email> [flags]")
	}
	action, rest := args[0], args[1:]

	fs := flag.NewFlagSet("admin "+action, flag.ContinueOnError)
	ov, err := registerCommonFlags(fs, rest)
	if err != nil {
		return err
	}
	// Role management is a CLI convenience and never serves traffic, so it
	// runs with dev-mode validation (no public_url or session secret required).
	ov.Dev = true

	email := fs.Arg(0)
	if email == "" {
		return fmt.Errorf("usage: haunt admin %s <email> [flags]", action)
	}

	cfg, err := config.Load(config.OsEnv{}, *ov)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()
	if err := st.Migrate(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	svc := service.NewReservations(st, cfg.Location(), cfg.Admins, cfg.PublicURL)
	var u *store.User
	if action == "promote" {
		u, err = svc.PromoteByEmail(context.Background(), email)
	} else {
		u, err = svc.DemoteByEmail(context.Background(), email)
	}
	if err != nil {
		return fmt.Errorf("%s %s: %w", action, email, err)
	}
	fmt.Printf("%s is now role %s\n", u.Email, u.Role)
	return nil
}

// runNotify sends a single test message through the configured email
// transport (Resend or SMTP) so operators can verify credentials before
// trusting the outbox worker. Like the admin subcommands it never serves
// traffic, so it runs with dev-mode config validation.
func runNotify(args []string) error {
	if len(args) == 0 || args[0] != "test" {
		return fmt.Errorf("usage: haunt notify test <email> [flags]")
	}
	fs := flag.NewFlagSet("notify test", flag.ContinueOnError)
	ov, err := registerCommonFlags(fs, args[1:])
	if err != nil {
		return err
	}
	ov.Dev = true

	to := fs.Arg(0)
	if to == "" {
		return fmt.Errorf("usage: haunt notify test <email> [flags]")
	}

	cfg, err := config.Load(config.OsEnv{}, *ov)
	if err != nil {
		return err
	}
	via := cfg.EmailProvider()
	if via == "" {
		return errors.New("email is not configured (set HAUNT_RESEND_API_KEY or HAUNT_SMTP_HOST)")
	}
	if via == "resend" {
		via = "Resend API (" + cfg.Resend.From + ")"
	} else {
		via = "SMTP " + cfg.SMTP.Host
	}
	mailer, err := notify.NewMailer(cfg, slog.Default())
	if err != nil {
		return err
	}
	msg := notify.Message{
		To:       to,
		Subject:  "Haunt test email",
		TextBody: "This is a test message from `haunt notify test`. Email delivery works.\n",
	}
	if err := mailer.Send(context.Background(), msg); err != nil {
		return fmt.Errorf("send test email to %s: %w", to, err)
	}
	fmt.Printf("test email sent to %s via %s\n", to, via)
	return nil
}

// backup writes a consistent snapshot of the database with VACUUM INTO. The
// destination must not exist yet, so cron jobs fail loudly on name collisions
// instead of silently skipping a night.
func backup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dest := fs.String("to", "", "destination file (default haunt-backup-YYYYMMDD-HHMMSS.db)")
	ov, err := registerCommonFlags(fs, args)
	if err != nil {
		return err
	}
	// Backups never serve traffic, so dev-mode validation applies (no public
	// URL or session secret required).
	ov.Dev = true

	cfg, err := config.Load(config.OsEnv{}, *ov)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	target := *dest
	if target == "" {
		target = fmt.Sprintf("haunt-backup-%s.db", time.Now().Format("20060102-150405"))
	}
	if err := st.Backup(context.Background(), target); err != nil {
		return err
	}
	fmt.Printf("backed up %s to %s\n", cfg.DBPath, target)
	return nil
}

// buildDeps assembles the router dependencies from config: session manager,
// OAuth providers (registered only when configured), and admin bootstrap.
func buildDeps(cfg *config.Config, st *store.Store) (httpapi.Deps, error) {
	secret := []byte(cfg.SessionSecret)
	if len(secret) == 0 {
		// Dev mode only: sessions do not survive a restart.
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return httpapi.Deps{}, fmt.Errorf("generate session secret: %w", err)
		}
		secret = buf
		slog.Info("config: ephemeral session secret (dev mode); pending logins do not survive restarts")
	}

	sm := auth.NewSessionManager(st, cfg.SessionTTL, !cfg.Dev)
	flow := auth.NewFlow(st, sm, secret, cfg.Admins)
	if cfg.Google.Enabled() {
		flow.Register(auth.NewGoogle(cfg.Google.ClientID, cfg.Google.ClientSecret, callbackURL(cfg, "google")))
	}
	if cfg.Entra.Enabled() {
		flow.Register(auth.NewEntra(cfg.Entra.Tenant, cfg.Entra.ClientID, cfg.Entra.ClientSecret, callbackURL(cfg, "entra")))
	}
	if cfg.GitHub.Enabled() {
		flow.Register(auth.NewGitHub(cfg.GitHub.ClientID, cfg.GitHub.ClientSecret, callbackURL(cfg, "github")))
	}
	if cfg.Facebook.Enabled() {
		flow.Register(auth.NewFacebook(cfg.Facebook.ClientID, cfg.Facebook.ClientSecret, callbackURL(cfg, "facebook")))
	}
	deps := httpapi.Deps{
		Cfg:          cfg,
		Sessions:     sm,
		Flow:         flow,
		Reservations: service.NewReservations(st, cfg.Location(), cfg.Admins, cfg.PublicURL),
		Store:        st,
	}
	if cfg.Dev {
		deps.Dev = auth.NewDevLogin(st, sm, cfg.Admins)
	}
	return deps, nil
}

func callbackURL(cfg *config.Config, provider string) string {
	return strings.TrimSuffix(cfg.PublicURL, "/") + "/auth/" + provider + "/callback"
}

// registerCommonFlags parses a subcommand's flags into config overrides.
func registerCommonFlags(fs *flag.FlagSet, args []string) (*config.Overrides, error) {
	ov := &config.Overrides{}
	fs.StringVar(&ov.Addr, "addr", "", "listen address (default :8080)")
	fs.StringVar(&ov.DBPath, "db", "", "sqlite database path (default ./haunt.db)")
	fs.StringVar(&ov.ConfigFile, "config", "", "path to YAML config file")
	dev := fs.Bool("dev", false, "development mode: loopback bind, dev login, disk template reload")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	ov.Dev = *dev
	return ov, nil
}

func setupLogging(level string) {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})
	slog.SetDefault(slog.New(h))
}
