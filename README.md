# The Haunt

A small reservation app for a cottage you share with friends and family.
Signed-in users request whole days, an admin approves or rejects them from a
queue, and everyone can see the calendar of pending and approved stays. Built
with Go, SQLite, htmx, and OAuth (Google, Microsoft Entra ID, GitHub, Facebook).

The architecture and product rules are documented in
[docs/build-plan.md](docs/build-plan.md).

## Quick start (local dev)

Requirements: Go 1.27 or newer. No C toolchain is needed; SQLite is the
pure-Go `modernc.org/sqlite` driver.

```bash
go build -o bin/haunt ./cmd/haunt   # or: scafctl run action build
./bin/haunt seed                    # optional demo users and reservations
./bin/haunt serve --dev             # http://127.0.0.1:8080
```

With `scafctl` installed, the repository tasks are:

```bash
scafctl run action build            # bin/haunt (version=<v> to stamp a version)
scafctl run action run              # build, then serve --dev
scafctl run action seed             # demo data into ./haunt.db
scafctl run action test             # go test -race ./...
scafctl run action lint             # gofmt check + go vet
scafctl run action smoke            # end-to-end curl walkthrough (scripts/smoke.sh)
```

In dev mode the app binds loopback, reloads templates from disk, and mounts a
dev login at `http://127.0.0.1:8080/login/dev`: type any email address and you
are signed in as that user. Emails are logged instead of sent unless an email
transport is configured. Never expose a dev-mode listener; cookies are not
marked Secure there.

## CLI

```text
haunt serve      run the web server (health at /healthz)
haunt seed       write demo users and reservations (--force to reseed over data)
haunt admin      promote|demote <email>: role grants from the CLI (audited)
haunt notify     test <email>: send a real message via the configured transport
haunt backup     snapshot the database to a new file via VACUUM INTO (--to PATH)
haunt version    print version
```

Common flags for every subcommand: `--addr`, `--db`, `--config <file.yaml>`,
`--dev`. The schema migrates automatically whenever a command opens the
database.

## Configuration

Settings resolve from lowest to highest precedence: YAML file (`--config`),
environment variables, CLI flags. Secrets are env-only by convention.

| Setting | Environment | YAML key | Default |
|---|---|---|---|
| Listen address | `HAUNT_ADDR` | `addr` | `:8080` |
| Database path | `HAUNT_DB` | `db_path` | `./haunt.db` |
| Time zone (cutoffs, "today") | `HAUNT_TZ` | `tz` | host local |
| Public base URL (required outside dev) | `HAUNT_PUBLIC_URL` | `public_url` | empty |
| Dev mode | `HAUNT_DEV` | `dev` | off |
| Admin emails (comma separated) | `HAUNT_ADMINS` | `admins` | empty |
| Session secret (16+ chars, required outside dev) | `HAUNT_SESSION_SECRET` | `session_secret` | empty |
| Session lifetime | `HAUNT_SESSION_TTL` | `session_ttl` | `336h` (14 days) |
| Notify worker interval | `HAUNT_NOTIFY_INTERVAL` | `notify_interval` | `15s` |
| Log level (debug, info, warn, error) | `HAUNT_LOG_LEVEL` | `log_level` | `info` |
| Resend API key | `HAUNT_RESEND_API_KEY` or `RESEND_API_KEY` | `resend.api_key` | empty |
| Resend from address | `HAUNT_RESEND_FROM` | `resend.from` | empty |
| SMTP host, port, user, password, from, tls | `HAUNT_SMTP_HOST`, `_PORT`, `_USERNAME`, `_PASSWORD`, `_FROM`, `_TLS` | `smtp.*` | empty |
| Google OAuth | `HAUNT_GOOGLE_CLIENT_ID`, `_SECRET` | `oauth.google.*` | empty |
| Entra ID OAuth | `HAUNT_ENTRA_CLIENT_ID`, `_SECRET`, `HAUNT_ENTRA_TENANT` | `oauth.entra.*` | empty |
| GitHub OAuth | `HAUNT_GITHUB_CLIENT_ID`, `_SECRET` | `oauth.github.*` | empty |
| Facebook OAuth | `HAUNT_FACEBOOK_CLIENT_ID`, `_SECRET` | `oauth.facebook.*` | empty |

Outside dev mode the server refuses to boot without a valid `public_url` and
session secret, and refuses dev mode on non-loopback addresses unless
`HAUNT_DEV_ALLOW_INSECURE=1` is set.

### OAuth app registration

Each provider you configure appears as a login button. Register one web OAuth
application per provider and set the redirect URI to
`<public_url>/auth/<provider>/callback`, for example
`https://haunt.example.com/auth/google/callback`.

- Google: Google Cloud console, OAuth consent screen (External), credentials of
  type "Web application". Scopes: `openid email profile`.
- Microsoft Entra ID: App registration, "Web" platform. Scopes: `openid email
  profile`. Set `HAUNT_ENTRA_TENANT` to your tenant id (or `common`).
- GitHub: Settings, Developer settings, OAuth Apps. Callback URL as above. The
  app needs the `user:email` read scope; users whose GitHub address is private
  must have a public primary email.
- Facebook: Meta for Developers (developers.facebook.com/apps/creation), select
  the "Authenticate and request data from users with Facebook Login" use case,
  then under Use cases → Customize add the `email` permission (`public_profile`
  is required and added automatically). Set Valid OAuth Redirect URIs to the
  callback URL above. While the app is in Development mode, only admins,
  developers, and testers listed on the app can log in; going live needs a
  verified Meta Business Account, App Review approval for `email`, and a
  published app. Accounts without a verified email are rejected at login. Under
  Basic Display, upload `assets/app-icon.png` as the app icon; it is generated
  from source with `go run ./scripts/genicon`.

Only providers with both client id and secret set are mounted; the rest stay
hidden on the login page.

### Email

Outbound mail goes through one transport, chosen automatically: Resend when an
API key is set, otherwise SMTP when a host is set, otherwise log-only (messages
are rendered to the server log and marked skipped). Resend wins when both are
configured. The from address must use a domain you verified with the provider.

```bash
export HAUNT_RESEND_API_KEY=re_xxx
export HAUNT_RESEND_FROM='The Haunt <stays@haunt.example.com>'
haunt notify test you@example.com   # proves the transport end to end
```

`HAUNT_SMTP_TLS` accepts `implicit`, `starttls`, or `opportunistic`.

## JSON API

A JSON mirror of the service layer lives under `/api/v1` (session cookie plus
the `X-CSRF-Token` header on unsafe methods):

```text
GET    /api/v1/me
GET    /api/v1/rules                     current house rules {"body","version","updated_at"}
GET    /api/v1/reservations?from=&to=&status=
POST   /api/v1/reservations              {"start_date","end_date","note","rules_version"}
GET    /api/v1/reservations/{id}
POST   /api/v1/reservations/{id}/cancel
DELETE /api/v1/reservations/{id}         owner/admin: hard-delete a rejected/cancelled row
POST   /api/v1/reservations/{id}/approve {"force":true} (admin)
POST   /api/v1/reservations/{id}/reject  {"reason":"..."} (admin)
GET    /api/v1/admin/queue               pending, oldest first (admin)
GET    /api/v1/users                     admin
PATCH  /api/v1/users/{id}                {"role","disabled"} (admin)
GET    /api/v1/audit?limit=&offset=      admin
```

Conflicting approvals return `409` with an `overlaps` array so a client can
show what collides before retrying with `"force":true`.

Pending requests must acknowledge the house rules: read `GET /api/v1/rules`
and send its `version` as `"rules_version"`. A missing acknowledgment returns
`400`; a version that an admin has since superseded returns `409`, and the
guest must re-read and send the new version. Admins edit the rules from the
web UI at `/admin/rules`; each save bumps the version, and pending requests
whose acknowledgment went stale are flagged in the queue and blocked from
approval until re-accepted. The stored body is plain source text; guest pages
render it as a limited Markdown subset (headings, bold, italic, lists) with
any typed HTML shown as escaped literal text.

## Deployment

The binary is a single static process: SQLite file, HTTP server, and notify
worker. Run it behind a TLS-terminating reverse proxy (Caddy, nginx, Fly.io,
Cloudflare in front of an origin). The app sends HSTS and expects the proxy to
set `X-Forwarded-For`; the auth rate limiter keys on it.

This repository's production deployment (Fly.io + Cloudflare + Resend at
hammerlehaunt.com) has step-by-step runbooks under
[docs/runbooks/](docs/runbooks/).

Required outside dev mode: `HAUNT_PUBLIC_URL`, `HAUNT_SESSION_SECRET` (16+
chars), and a writable database directory. Put admins in `HAUNT_ADMINS` so the
first login of those addresses gets the admin role.

### systemd

```ini
# /etc/systemd/system/haunt.service
[Unit]
Description=Haunt cottage reservations
After=network-online.target
Wants=network-online.target

[Service]
User=haunt
Group=haunt
StateDirectory=haunt
EnvironmentFile=/etc/haunt/haunt.env
ExecStart=/usr/local/bin/haunt serve --db /var/lib/haunt/haunt.db
Restart=on-failure
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/var/lib/haunt
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

`/etc/haunt/haunt.env` holds the secrets (`HAUNT_SESSION_SECRET=...`,
`HAUNT_PUBLIC_URL=https://haunt.example.com`, `HAUNT_ADMINS=...`,
`RESEND_API_KEY=...`). Then:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now haunt
curl -fsS http://127.0.0.1:8080/healthz
```

### Dockerfile

```dockerfile
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/haunt ./cmd/haunt

FROM alpine:3.21
RUN adduser -D -H -u 10001 haunt
COPY --from=build /out/haunt /usr/local/bin/haunt
USER haunt
ENV HAUNT_ADDR=0.0.0.0:8080 \
    HAUNT_DB=/data/haunt.db
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["haunt"]
CMD ["serve"]
```

Build and run with a volume for the database:

```bash
docker build -t haunt .
docker run -d --name haunt -p 8080:8080 \
  -v haunt-data:/data \
  -e HAUNT_PUBLIC_URL=https://haunt.example.com \
  -e HAUNT_SESSION_SECRET="$(openssl rand -hex 32)" \
  -e HAUNT_ADMINS=you@example.com \
  haunt
```

### Backups

`haunt backup` writes a consistent snapshot with SQLite `VACUUM INTO`. The
destination must not exist yet, so nightly cron jobs fail loudly on name
collisions instead of silently skipping a night:

```cron
15 3 * * * haunt backup --db /var/lib/haunt/haunt.db \
  --to /var/backups/haunt/$(date +\%Y\%m\%d).db
```

Restore by pointing `HAUNT_DB` (or `--db`) at a copy of the snapshot file.

## Testing

```bash
go test -race ./...     # or: scafctl run action test
scripts/smoke.sh        # boots a throwaway dev server and walks the golden path
```
