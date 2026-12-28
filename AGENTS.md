# AGENTS.md

Working notes for AI coding agents (OpenCode and similar) in this repository.
Read this before changing code, and read `REVIEW.md`-style repo conventions in
the surrounding code before writing comments.

## What this is

The Haunt: a single-binary cottage reservation app. Go 1.27, stdlib
`net/http`, pure-Go SQLite (`modernc.org/sqlite`, no CGO), Resend for email,
OIDC-style social login (Google live; GitHub, Facebook and dev-login
implemented). The repo is **public**: never commit secrets, personal emails,
account IDs, or local paths.

## Commands

```bash
scafctl run action build|test|lint|run|seed|clean   # repo task runner (actions.yaml)
go build -trimpath -ldflags "-s -w" -o bin/haunt ./cmd/haunt
go test -race ./...
scripts/smoke.sh          # boots a throwaway dev server, walks the golden path
```

## Architecture map

| Path | Responsibility |
|---|---|
| `cmd/haunt/main.go` | CLI wiring (serve, seed, admin, notify, backup, version); registers auth providers |
| `internal/config` | Env/YAML/flag config with fail-fast boot gates (see below) |
| `internal/domain` | Pure domain types and rules |
| `internal/store` | SQLite persistence; append-only SQL in `migrations/` (embedded) |
| `internal/service` | Application services between web and store |
| `internal/auth` | Provider flow (`flow.go`), OIDC (`oidc.go`), GitHub, Facebook, dev-login, sessions, CSRF, rate limiting |
| `internal/notify` | Resend client, email templates under `templates/`, queued send worker |
| `internal/web` | Handlers, html/template pages, static assets |
| `internal/httpapi` | Route table and server construction |

Schema migrates automatically whenever a command opens the database. Migrations
are append-only; never edit an applied migration.

## Boot gates (non-dev mode)

The app refuses to start outside `--dev` unless:

- `HAUNT_PUBLIC_URL` is set
- `HAUNT_SESSION_SECRET` is set (16+ chars)
- `HAUNT_RESEND_FROM` is set whenever `RESEND_API_KEY` is set (never set one
  without the other)
- `HAUNT_ADDR` binds loopback when dev mode is forced (this trips the
  `haunt backup` CLI, see gotchas)

## Deployment facts (production)

- Host: Fly.io app `haunt`, region `iad`, one `shared-cpu-1x` (256 MB).
  **Never scale beyond 1 machine**: two machines sharing the SQLite volume
  corrupts the database. `auto_stop_machines = "off"`.
- Storage: one 1 GB volume mounted at `/data` (`HAUNT_DB=/data/haunt.db`).
- Domain: `hammerlehaunt.com` + `www`, DNS on Cloudflare, all records
  **DNS-only (gray cloud)**. Orange-cloud proxying breaks Fly's Let's Encrypt
  TLS-ALPN renewal.
- CI: `.github/workflows/fly-deploy.yml` deploys on every push to `main`
  using the `FLY_API_TOKEN` repo secret. Merge to `main` means deploy.
- Runtime secrets live in Fly (`fly secrets list -a haunt`), mirrored locally
  in gitignored `local/secrets.env` (0600). Never echo their values.
- Email: Resend sending domain `hammerlehaunt.com` verified; from-address is
  `The Haunt <stays@hammerlehaunt.com>`.
- Login: Google OAuth live. Facebook provider is mounted in production
  (credentials deployed). The Facebook app (`hammerlehaunt`, consumer
  category) is unpublished and in Development mode, so only admins, developers
  and listed testers can log in with it. App Review is not required for that
  role usage: `email` and `public_profile` are Standard Access with "Ready for
  testing" status. Going Live is blocked only by Meta Business Verification; a
  Sole Proprietor submission was pending as of Dec 2026. No registered company
  is required, but documents must match the legal name on the form. After
  approval: publish the Facebook Login use case, flip the app to Live, and
  answer the annual Data Use Checkup once Meta emails it.

Runbooks with step-by-step operations: `docs/runbooks/fly-deploy.md` and
`docs/runbooks/backup-restore.md`.

## Gotchas

- `haunt backup` forces dev mode, which trips the non-loopback address guard
  on a deployed machine. Run backups through `fly ssh console` with
  `HAUNT_ADDR=127.0.0.1:8080` (see the backup runbook).
- Resend API: domain `region` must be `"us-east-1"` (422 otherwise), and
  verification requires an explicit `POST /domains/:id/verify`.
- `fly certs` needs `--app haunt` when the CLI context is ambiguous.
- Meta Business Verification documents must show the exact legal name entered
  on the form; a personal bank statement or utility bill works for a Sole
  Proprietor, a business license alone does not. Review takes up to ~14
  business days.
- Meta's developers.facebook.com app pages redirect to business.facebook.com
  under a different numeric ID (the business portfolio, not the app). Match
  apps by name (`hammerlehaunt`), never by URL.
- SQLite serializes writers; Fly concurrency stays capped (32 soft / 64 hard).

## Code conventions

- Present-tense comments stating what and why now; no PR/issue narration,
  no authorship tags. Document each invariant once on its owner type.
- Tests colocated with source (`*_test.go`); internal tests use `_internal_test`
  naming for white-box cases.
- Secrets are env-only by convention; YAML never holds them.
- Conventional Commits, signed (`git commit -S`), on feature branches; PRs
  squash-merge to `main`.
