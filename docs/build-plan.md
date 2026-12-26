# The Haunt — Cottage Reservation App · Build Plan

A single-binary Go application for reserving whole days at a cottage. People
sign in with Google, Entra ID, or GitHub, request a date range, and admins
approve or reject requests from a conflict-aware queue. Requests and approved
reservations are visible to everyone; rejected and cancelled ones stay private
to their owner and the admins. Email notifications keep admins and owners
informed of state changes.

## Validation

- Verdict: **implement**. Greenfield repo (only `docs/` exists today), so there
  is no prior art to conflict with. The spec is internally consistent: whole-day
  ranges, manual conflict resolution, and a small trusted user population make a
  single binary with SQLite the right size of system.
- Honored constraints: module `github.com/kcloutier/haunt`, binary `haunt`,
  SQLite via `modernc.org/sqlite` (pure Go, no cgo), OAuth with Google/Entra/
  GitHub, whole days only (`YYYY-MM-DD`, no time-of-day in the reservation
  model), max 30 days per request, manual conflict resolution with force
  confirm, full admin powers plus append-only audit log, SMTP email
  notifications.
- Chosen design vs rejected shortcuts:
  - **Server-rendered `html/template` + htmx embedded with `go:embed`** (chosen,
    per your answer) over a React SPA. No Node toolchain, one build artifact,
    handlers testable with `httptest`.
  - **Stdlib `net/http.ServeMux`** (Go 1.22+ method and wildcard patterns) over
    chi/gin. One fewer dependency, sufficient routing for this surface.
  - **Plain `database/sql` with embedded SQL and migrations** over an ORM or
    sqlc. The query set is small; hand-written SQL keeps the overlap and
    transaction semantics explicit. sqlc can be introduced later without
    changing the repository seams.
  - **A `service` layer owning every use case** over putting logic in handlers.
    HTTP and CLI layers stay thin (zero domain rules), which is also what makes
    the JSON API and the HTML pages share one source of truth.
  - **Transactional outbox for email** (rows written in the same SQLite
    transaction as the state change, drained by a background worker with
    retries) over sending SMTP synchronously inside the request or keeping an
    in-memory queue. Outbox rows survive crashes and restarts, a dead SMTP
    server never fails a reservation mutation, and tests can assert on queued
    rows without a mail server.
  - Rejected: per-day reservation rows (you chose whole-reservation cancel),
    automatic conflict arbitration or first-come auto-approval (you chose manual
    admin resolution), and JWT sessions (server-side session rows in SQLite are
    simpler to revoke and need no key management).

## Settled Product Rules

These encode the decisions from discussion; they are normative for
implementation.

1. **Whole days.** Dates are stored and compared as `YYYY-MM-DD` text. A
   reservation is an inclusive range `[start, end]`. Length in days is
   `end - start + 1` and must be between 1 and 30. Owner requests must have
   `start` on or after today (`HAUNT_TZ`, Product Rules 8); admins may
   backfill past dates through direct create (retroactive logging of a stay
   that already happened).
2. **Statuses.** `pending`, `approved`, `rejected`, `cancelled`. Transitions:
   - `pending → approved` (admin, possibly with force)
   - `pending → rejected` (admin)
   - `pending → cancelled` (owner withdraws their own pending request)
   - `approved → cancelled` (owner, only while `start` is strictly in the
     future; admin at any time)
   - Terminal rows (`rejected`, `cancelled`) may be **deleted** by their owner,
     or by an admin clearing stale requests (hard delete of the reservation
     row; audit history remains). Live rows are undeletable by anyone.

   There is **no in-place editing**: to change dates or the note, the owner
   cancels and re-requests. Re-requesting resets `requested_at`, so it moves
   to the back of the admin queue; this is accepted deliberately for v1.
3. **Visibility.** Every signed-in user sees all `pending` and `approved`
   reservations, including who owns them. `rejected` and `cancelled` rows are
   visible only to their owner and admins.
4. **Manual conflicts.** Overlapping `pending` requests are allowed to coexist.
   The admin queue is sorted by `requested_at` ascending (oldest first) and each
   entry lists the reservations it overlaps, with their status and timestamps so
   the admin can see who asked first. Approving a request that overlaps an
   already **approved** reservation requires an explicit `force` confirmation;
   without it the API rejects with a conflict error. Overlap between two
   approved reservations is therefore only possible through deliberate force.
5. **Admin powers.** Approve/reject (with force), create reservations directly
   (created as `approved`), cancel any reservation at any time, list and manage
   users including role changes (`user ↔ admin`, disable/enable), and read the
   audit log. Disabling a user immediately revokes all of their active sessions
   (session rows deleted in the same transaction); re-enabling does not restore
   them.
6. **Admin bootstrap (config list, grants only).** Config holds an exact-match
   allowlist of admin emails (`admins:` in the config file, or `HAUNT_ADMINS`
   as a comma-separated list). On each login, if the user's provider-verified
   email matches an entry (case-insensitive), their role is set to `admin`
   idempotently and a `user.role_bootstrap` audit row is written with actor
   `NULL` (system). The config list can only **grant** admin, never revoke:
   removing an email does not demote anyone. The UI and CLI refuse to demote a
   config-listed admin (error: managed by config), so for listed emails the
   config is the single source of truth and the DB owns every other role
   change. Matching applies only to provider-verified emails, same trust rule
   as account linking. `haunt admin promote/demote` remains for one-off grants
   to people outside the list and as a repair tool.
7. **Audit log.** Append-only, one row per state change and admin action. No
   updates or deletes ever target this table.
8. **"Today" for cancel cutoffs** uses the cottage's configured timezone
   (`HAUNT_TZ`, default `Local`), since a whole-day cottage booking is a
   physical-location concept.
9. **Email notifications.** Every state change that matters to someone sends
   mail through the transactional outbox (see Email Notifications below):
   admins learn about new requests; owners learn about approve, reject, and
   admin-initiated cancellation; owners whose approved days were force-overlapped
   learn their dates are now contested. Owner-initiated actions (withdraw, self
   cancel, delete) send nothing because the actor already knows.

## Architecture and Seams

```text
cmd/haunt/            Thin CLI: serve, migrate, seed, backup, admin
                      promote/demote, notify test, version. Wires httpapi +
                      notify worker and owns the process lifecycle
internal/config/      Flags + env loading (addr, db path, tz, OAuth secrets,
                      SMTP settings, public URL, admin email list, dev mode)
                      with fail-fast validation at boot: production mode
                      refuses to start on missing or inconsistent settings
                      (enabled provider without a client secret, SMTP host set
                      without from-address)
internal/domain/      Pure domain: DateRange, statuses + transitions, overlap,
                      validation rules. No DB, no HTTP, no time.Now (clock passed in)
internal/store/       SQLite via database/sql + modernc.org/sqlite. Embedded
                      migrations, repository implementations (incl. email outbox),
                      tx helpers
internal/auth/        OAuth2 providers (golang.org/x/oauth2), identity upsert,
                      server-side sessions, cookie + CSRF middleware pieces
internal/service/     Use cases (the deep module): request, approve/reject with
                      force, cancel, delete, visibility-scoped lists, admin queue
                      with overlap annotations, user/role management. Enforces
                      authz + validation + audit + outbox enqueue in one
                      transaction per mutation
internal/notify/      Mailer interface (SMTP via github.com/wneessen/go-mail, plus
                      log-only mode), embedded email templates per event, outbox
                      worker with retry/backoff
internal/httpapi/     Routing, middleware chain, thin handlers, JSON API under
                      /api/v1, HTML page handlers, error-to-status mapping
internal/web/         go:embed templates/, static/ (htmx.min.js, app.css)
```

Dependency direction is one-way: `httpapi → service → {domain, store, auth}`.
`notify` depends on `store` + `config` and is started by `cmd/haunt` beside the
HTTP server. `domain` imports nothing internal. Handlers and CLI call only
`service`.

### Process lifecycle

`haunt serve` handles `SIGINT`/`SIGTERM` with a graceful shutdown: stop
accepting connections, let in-flight requests finish (10s cap), signal the
notify worker to stop claiming new outbox rows and let any in-flight send
finish (unsent rows stay `pending` for the next process), then close SQLite.
Startup order is the reverse: validate config, open DB + run migrations, start
the notify worker, then listen. Config validation is fail-fast: production mode
exits with a clear message rather than discovering a broken OAuth or SMTP
setting at first use.

### Data model (SQLite)

```sql
CREATE TABLE users (
  id          INTEGER PRIMARY KEY,
  email       TEXT NOT NULL UNIQUE,           -- stored lowercase
  name        TEXT NOT NULL DEFAULT '',
  avatar_url  TEXT NOT NULL DEFAULT '',
  role        TEXT NOT NULL CHECK (role IN ('user','admin')),
  disabled    INTEGER NOT NULL DEFAULT 0,
  created_at  TEXT NOT NULL
);

CREATE TABLE oauth_identities (
  provider  TEXT NOT NULL CHECK (provider IN ('google','entra','github','dev')),
  subject   TEXT NOT NULL,
  user_id   INTEGER NOT NULL REFERENCES users(id),
  PRIMARY KEY (provider, subject)
);

CREATE TABLE reservations (
  id             INTEGER PRIMARY KEY,
  owner_id       INTEGER NOT NULL REFERENCES users(id),
  start_date     TEXT NOT NULL,              -- YYYY-MM-DD, inclusive
  end_date       TEXT NOT NULL,              -- YYYY-MM-DD, inclusive
  status         TEXT NOT NULL CHECK (status IN ('pending','approved','rejected','cancelled')),
  note           TEXT NOT NULL DEFAULT '',
  requested_at   TEXT NOT NULL,              -- ordering for the admin queue
  decided_by     INTEGER REFERENCES users(id),
  decided_at     TEXT,
  force_approved INTEGER NOT NULL DEFAULT 0  -- approved over an approved overlap
);
CREATE INDEX idx_res_status_range ON reservations(status, start_date, end_date);
CREATE INDEX idx_res_owner        ON reservations(owner_id, status);

CREATE TABLE sessions (
  token_hash TEXT PRIMARY KEY,               -- SHA-256 of the random cookie value
  user_id    INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  last_seen  TEXT NOT NULL
);

CREATE TABLE audit_log (                      -- append-only, ever
  id        INTEGER PRIMARY KEY,
  at        TEXT NOT NULL,
  actor_id  INTEGER REFERENCES users(id),     -- NULL for CLI/system actions
  action    TEXT NOT NULL,                    -- e.g. reservation.approve
  entity    TEXT NOT NULL,                    -- reservation | user | session
  entity_id INTEGER NOT NULL,
  details   TEXT NOT NULL DEFAULT '{}'        -- JSON: force flag, prior status, role change...
);

CREATE TABLE email_outbox (                   -- transactional outbox for mail
  id              INTEGER PRIMARY KEY,
  event           TEXT NOT NULL,              -- reservation.requested etc.
  recipient       TEXT NOT NULL,
  subject         TEXT NOT NULL,              -- rendered at enqueue time (snapshot)
  body_text       TEXT NOT NULL,
  body_html       TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL CHECK (status IN ('pending','sent','failed','skipped')),
  attempts        INTEGER NOT NULL DEFAULT 0,
  last_error      TEXT NOT NULL DEFAULT '',
  next_attempt_at TEXT NOT NULL,              -- backoff scheduling
  created_at      TEXT NOT NULL,
  sent_at         TEXT
);
CREATE INDEX idx_outbox_due ON email_outbox(status, next_attempt_at);
```

Overlap predicate for inclusive ranges (lexicographic compare is valid on ISO
dates): `a.start_date <= b.end_date AND b.start_date <= a.end_date`.

SQLite pragmas: `journal_mode=WAL`, `busy_timeout=5000`, `foreign_keys=ON`.
Every mutation runs in a transaction; approve/reject use `BEGIN IMMEDIATE` so
the conflict check and the status flip cannot race another admin's approve.

### Auth flow

1. `GET /login` lists enabled providers.
2. `GET /auth/{provider}/begin` generates `state` (plus PKCE where the provider
   supports it), sets a short-lived HttpOnly state cookie, redirects to the
   provider.
3. `GET /auth/{provider}/callback` validates state, exchanges the code, reads
   `subject`, email, name, avatar. Identity lookup by `(provider, subject)`; on
   miss it creates a user (role `user`) or links to an existing user only when
   the provider asserts a verified email equal to that user's (see Risks). If
   the verified email is on the config admin list, role becomes `admin` with a
   `user.role_bootstrap` audit row (Product Rules 6).
4. A new session row is inserted (rotating on every login), cookie set: random
   256-bit token, `HttpOnly; Secure; SameSite=Lax`, sliding window
   (`HAUNT_SESSION_TTL`, default 14 days).
5. Mutating requests require a CSRF token (double-submit cookie issued by the
   middleware chain in `internal/auth`, sent by htmx from a `<meta>` tag;
   `golang.org/x/net/csrf` does not exist, so the pattern is implemented
   in-house).

Provider specifics: Google and GitHub are standard `golang.org/x/oauth2`
endpoints. Entra uses a configurable tenant URL (`{tenant}/oauth2/v2.0/auth...`)
with the `openid profile email` scopes. Client IDs/secrets come from env only:
`HAUNT_GOOGLE_CLIENT_ID/SECRET`, `HAUNT_ENTRA_TENANT/CLIENT_ID/CLIENT_SECRET`,
`HAUNT_GITHUB_CLIENT_ID/SECRET`.

### Email notifications

Mail is produced by the service layer inside the same transaction as the state
change (audit row + outbox rows commit together) and delivered by a background
worker in `internal/notify`. Rendering happens at enqueue time so a retry days
later sends the content that was true when the event happened.

Events (v1):

| Event | Recipients | Trigger |
|---|---|---|
| `reservation.requested` | all admins: every user with role `admin` plus config admin emails even if they have not logged in yet | a signed-in user creates a request |
| `reservation.approved` | owner | admin approves (force approvals say so and list the overlapping days) |
| `reservation.rejected` | owner | admin rejects; optional reason included when provided |
| `reservation.cancelled_by_admin` | owner | admin cancels their pending or approved reservation (dates, who cancelled) |
| `reservation.overlapped_force` | owners of existing approved reservations that now overlap a force-approved one | admin force approves; explains the contested dates and links to the queue |

No email for owner-initiated withdraw, self-cancel, or delete; admin deletes of
terminal rows are likewise silent. Admin direct creates are visible in the
calendar and queue without mail.

Worker behavior: poll every `HAUNT_NOTIFY_INTERVAL` (default 15s), claim due
`pending` rows in a transaction, send via the Mailer, mark `sent`, or bump
`attempts` with exponential backoff (1m doubling, capped at 2h) and mark
`failed` after 8 attempts. Failed rows are visible to admins on a small status
panel and in logs; the README documents pruning `sent` rows older than 90 days.

Mailer: `github.com/wneessen/go-mail` (context-aware SMTP with STARTTLS and
SMTPS) behind a small `Mailer` interface. When `HAUNT_SMTP_HOST` is unset the
worker runs in log-only mode: it renders each email to the server log and marks
rows `skipped`, so development needs no mail server. Config: `HAUNT_SMTP_HOST`,
`_PORT`, `_USERNAME`, `_PASSWORD`, `_FROM`, `_TLS` (`implicit|starttls|
opportunistic`), and `HAUNT_PUBLIC_URL` for links inside emails. Templates are
embedded `text/template` pairs (subject, text body, minimal HTML alternative)
per event under `internal/notify/templates/`.

### HTTP surface

Pages (HTML, htmx fragments when the `HX-Request` header is present):

| Route | Who | Purpose |
|---|---|---|
| `GET /` | signed-in | Month calendar + inline request form + list of visible (pending/approved) reservations; `POST /request` re-renders the calendar fragment so new pending dates show immediately |
| `GET /mine` | signed-in | Own reservations incl. rejected/cancelled, cancel/delete buttons |
| `GET /login`, `/auth/...` | public | OAuth flow above |
| `GET /admin/queue` | admin | Pending queue oldest-first with overlap annotations, approve/reject, force confirm dialog |
| `GET /admin/reservations/new` | admin | Direct create (lands as approved) |
| `GET /admin/users` | admin | User list, role change, disable/enable |
| `GET /admin/audit` | admin | Audit log viewer (newest first, paginated) |
| `GET /admin/email` | admin | Outbox status: pending, failed with last error, recent sent |

JSON API under `/api/v1` (same service layer; the HTML pages call it through
server code, external callers can use it directly):

| Method + path | Who | Notes |
|---|---|---|
| `GET /reservations?from&to&status` | signed-in | Visibility rules applied server-side |
| `POST /reservations` | signed-in | `{start_date, end_date, note}`; admin may add `"status":"approved"` for direct create |
| `GET /reservations/{id}` | owner/admin if private | 404 for invisible rows (no existence leak) |
| `POST /reservations/{id}/cancel` | owner or admin | Owner rules per Product Rules 2 |
| `DELETE /reservations/{id}` | owner | Only own `rejected`/`cancelled` rows |
| `POST /reservations/{id}/approve` | admin | Body `{force: bool}`; 409 with overlap details when force is missing |
| `POST /reservations/{id}/reject` | admin | Optional `{reason}` stored in audit details and emailed to owner |
| `GET /admin/queue` | admin | Pending, oldest first, each with overlaps + timestamps |
| `GET /users`, `PATCH /users/{id}` | admin | Role change, disable/enable; audited; config-listed admins cannot be demoted |
| `GET /audit` | admin | Paginated audit log |

Middleware chain: request id + structured logging → recover → session load
(disabled users are treated as signed out) → require-auth (except login routes)
→ require-admin (`/admin*`, admin API paths) → CSRF on unsafe methods. Security
headers (`CSP` allowing self-hosted htmx, `X-Content-Type-Options`, referrer
policy) on every response.

### CLI

```text
haunt serve                 --addr :8080 --db ./haunt.db [--config file] [--dev]
haunt migrate               applies embedded migrations (serve also auto-migrates)
haunt seed                  idempotent demo users + reservations for local testing (--force to reseed)
haunt backup <file>         consistent online snapshot via `VACUUM INTO` (safe while serve runs)
haunt admin promote <email> creates the user if absent, sets role=admin (audited)
haunt admin demote  <email> sets role=user (refuses config-listed and last admin)
haunt notify test <email>   sends a test message through the configured SMTP to verify settings
haunt version
```

The config admin list is the primary day-one bootstrap (Product Rules 6);
`admin promote/demote` covers one-off grants outside the list and repair, and
the web UI owns routine role management.

### Local development and debugging

The whole app is one binary against a file-based SQLite DB, so local work needs
no Docker or services. The pieces that make the loop fast:

- **`haunt serve --dev`** (or `HAUNT_DEV=1`) turns on development affordances:
  - Binds to loopback by default and **refuses a non-loopback `--addr`** unless
    `HAUNT_DEV_ALLOW_INSECURE=1`, so dev mode cannot accidentally become an
    open door. Startup prints a loud DEV MODE banner on every run.
  - **Dev login provider**: `/login` gains a "sign in as" picker (free-form
    email/name plus one-click buttons for seeded demo users). It creates the
    user with role `user`, subject to the same config admin list bootstrap
    rule as OAuth logins, so dev mode alone never mints admins. Audited as
    `user.dev_login`. This removes OAuth app registration from the day-to-day
    inner loop; real provider flows are still testable by configuring them.
  - Session cookies drop the `Secure` attribute on plain `http://localhost`
    (production default stays `Secure`); CSRF protection remains enforced.
  - Templates and static files are served from disk with reload instead of the
    embedded copies, so UI edits show on refresh without rebuilding.
  - `net/http/pprof` on a separate loopback-only listener, and
    `--log-level debug` adds request logging plus full rendered email previews
    (the log-only SMTP mode already prints mail instead of sending).
- **`haunt seed`** writes idempotent demo data: two admins (matching the
  config admin list), a few plain users, and reservations covering every status
  including one deliberate overlapping pair so the admin queue annotations and
  force-approve dialog can be exercised immediately. It refuses to run against
  a database that already has reservations unless `--force`.
- **OAuth on localhost**: README documents the per-provider redirect URI
  (`http://localhost:8080/auth/{provider}/callback`) and env vars; dev login
  covers everything else.
- **scafctl task runner** (`./actions.yaml`, auto-discovered at the repo root):
  `scafctl run action run` (dev flags against a fresh `./haunt.db`),
  `scafctl run action test` (`go test -race ./...`), `scafctl run action lint`
  (`gofmt` check + `go vet`). `.gitignore` covers `haunt.db*` (WAL and SHM
  siblings).

## Implementation Steps

Each step is independently testable and lands green (build + vet + tests).

| # | Step | Size |
|---|---|---|
| 1 | Scaffold: `go.mod` (Go 1.23+), `cmd/haunt`, config load + fail-fast validation, `serve` with health endpoint and graceful shutdown skeleton (SIGTERM, drain), scafctl task runner `./actions.yaml` (`build/test/lint`) | M |
| 2 | `domain`: DateRange parse/validate, 1 to 30 day cap, overlap predicate, status transition table; table-driven tests | S |
| 3 | `store`: open DB (WAL, busy_timeout), embedded migrations runner (incl. `email_outbox`), user + identity repos | M |
| 4 | `auth`: provider registry (google/entra/github), begin/callback handlers, identity upsert + verified-email linking, config admin bootstrap on login, session store + cookie middleware | M |
| 5 | CSRF + auth/session middleware chain with `httptest` coverage (valid, expired, revoked session) | S |
| 6 | Dev mode: `--dev` flag + config, loopback guard, dev login provider (`user.dev_login`, audited), non-Secure cookies on localhost, disk template/static reload, pprof listener; `haunt seed` demo data incl. an overlapping pair | M |
| 7 | `store` + `service`: create request (validation incl. past-date rejection, requested_at), overlap query, audit + admin-notification outbox rows in one tx | M |
| 8 | `service`: visibility-scoped lists, owner cancel/withdraw rules with tz-aware today cutoff, owner delete of terminal rows | M |
| 9 | `service`: admin queue with overlap annotations; approve/reject in `BEGIN IMMEDIATE`; force path returns 409 + overlaps when unforced; outbox rows for approved/rejected/cancelled-by-admin/overlapped-force events | M |
| 10 | `service` + CLI: user/role management with session revocation on disable, last-admin guard, config-managed demotion refusal, `haunt admin promote/demote` | M |
| 11 | `notify`: Mailer interface, go-mail SMTP impl + log-only mode, embedded templates per event, outbox worker with claim/backoff/max-attempts and clean stop on shutdown; `haunt notify test` | M |
| 12 | `web`: responsive layout (usable on phones at the cottage), calendar + visible list, request form with htmx validation feedback, `/mine` page | M |
| 13 | Admin UI: queue with overlap timestamps and force-confirm dialog, direct create, users page, audit viewer, outbox status panel | M |
| 14 | JSON API wiring under `/api/v1` mirroring the service, error-to-status mapping table | S |
| 15 | Hardening + docs: security headers, auth rate limiting, `haunt backup` (`VACUUM INTO`), README (setup, local dev with `scafctl run action run`/dev login, OAuth app registration per provider, SMTP config) plus a deployment section (systemd unit example, minimal Dockerfile), smoke script | M |

## Error Handling

- Sentinel errors in `domain`/`service`, wrapped with `%w`:
  `ErrInvalidDate`, `ErrRangeTooLong`, `ErrEmptyRange`, `ErrBadTransition`,
  `ErrNotOwner`, `ErrCancelTooLate`, `ErrConflictUnforced` (carries the
  overlapping approved reservations), `ErrNotFound`, `ErrLastAdmin`,
  `ErrConfigManagedRole`, `ErrDisabled`.
- One table-driven mapper in `httpapi` converts sentinels to status + JSON/HTML
  errors (400 validation, 401 no session, 403 role/ownership, 404 invisible or
  missing, 409 conflict/bad transition/last admin/config-managed role).
  Invisible private rows are 404, never 403, to avoid leaking existence.
- OAuth failures (state mismatch, exchange error, unverified email collision)
  redirect to `/login` with a generic flash message; details go to the server log.
- SMTP failures never fail or roll back the triggering mutation: the outbox row
  retries with backoff and lands in `failed` for the admin panel after max
  attempts. Template rendering errors are bugs, not runtime states: they panic
  in tests and log-and-mark-failed in production.

## Testing Strategy

- `domain`: exhaustive table tests for date parsing (including malformed and
  non-canonical forms), range length boundaries (0, 1, 30, 31 days), overlap
  adjacency (touching ranges like Jan 5 to Jan 6 vs Jan 6 to Jan 8 overlap on
  Jan 6), and every legal/illegal status transition.
- `store` + `service`: real SQLite on temp files (pure Go driver makes this
  cheap), no mocks. Cover: request creation, queue ordering by `requested_at`,
  approve-over-approved without force failing and with force succeeding plus
  audit row, concurrent double-approve via two goroutines (one must lose),
  cancel cutoff at the tz-midnight boundary, past-date request rejection (admin
  direct create exempt), owner vs admin permissions, delete only on terminal own
  rows, session revocation when a user is disabled. Assert outbox rows commit
  and roll back with their transactions (a rejected approve enqueues nothing).
- `notify`: worker against a stub Mailer (success, transient error then retry
  with growing backoff, permanent failure after max attempts), template golden
  files per event, log-only mode marks rows `skipped`, and clean stop mid-send
  (the row stays `pending` for the next process). Real SMTP exercised by the
  manual `haunt notify test` command, not CI.
- `auth`: fake provider (`httptest` server) driving begin/callback, identity
  creation vs linking, config admin bootstrap on first login, session rotation
  and revocation; dev login respects the config admin list and is refused when
  dev mode is off.
- `httpapi`: `httptest` integration through the full middleware chain for each
  endpoint's happy path plus one authz denial; `-race` on the whole suite.

## Risks and Guardrails

- **Account linking by email** can let an attacker who controls the same email
  on a second provider claim an existing account. Mitigation: link only when
  the provider marks the email verified (Google/Entra/GitHub all expose this),
  and audit every link. The same verified-email rule gates config admin
  bootstrap, so the admin list cannot be claimed by an unverified identity.
- **Config as a privilege-granting artifact**: the admin email list and SMTP
  credentials are secrets-adjacent. README requires config file mode `0600` or
  env-only injection, and admin grants are always audited.
- **Open redirect** after OAuth callback: post-login redirect target must be a
  path allowlist (stored in the state cookie), never an absolute URL from the
  query string.
- **SQLite write concurrency**: WAL handles this app's scale, but the design
  assumes one `haunt serve` process per database file; documented in README.
- **Dev mode in production**: the dev login provider is a full authentication
  bypass, so `--dev` requires the loopback bind guard (non-loopback needs an
  explicit insecure opt-out env var), prints a startup banner, and the README
  states production deployments never set it.
- **Force approve** is intentionally loud: confirm dialog listing the exact
  overlapping days, `force_approved` flag on the row, dedicated audit action,
  and mail to every existing owner whose days became contested.
- **Email privacy**: recipients are limited to admins and the affected owner;
  no email ever lists other users' private (rejected/cancelled) reservations.
- **Backup story**: single file DB; `haunt backup <file>` takes a consistent
  online snapshot via `VACUUM INTO` while `serve` runs, and README documents a
  cron copy of that output.

## Out of Scope (v1)

Per-day cancellation and mid-stay trimming, upcoming-stay reminder emails and
other scheduled digests (the outbox design adds them as new events later),
transactional email APIs (Postmark/SendGrid) behind the Mailer interface,
waitlists or auto-arbitration of overlaps, multi-cottage support, iCal export,
public unauthenticated browsing (all reads require login), non-OAuth sign-in.
