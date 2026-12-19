# Runbook: Fly.io deployment (hammerlehaunt.com)

Operational guide for the production deployment of The Haunt on Fly.io.
Design rationale lives in `AGENTS.md` and the README; this file is procedures.

## Topology

| Piece | Value |
|---|---|
| Fly app | `haunt` (region `iad`) |
| Machine | 1x `shared-cpu-1x`, 256 MB, always on (`auto_stop_machines = "off"`) |
| Volume | `sqlite_data`, 1 GB, mounted at `/data` (`HAUNT_DB=/data/haunt.db`) |
| Domains | `hammerlehaunt.com`, `www.hammerlehaunt.com` (Fly-managed Let's Encrypt certs) |
| DNS | Cloudflare zone, all records **DNS-only (gray cloud)** |
| Email | Resend, verified sending domain `hammerlehaunt.com` |
| CI | `.github/workflows/fly-deploy.yml`: push to `main` deploys (`FLY_API_TOKEN` repo secret) |

Hard rule: **exactly one machine, always.** SQLite on a shared volume does not
survive two writers. `fly scale count 1` is the fix if drift ever appears.

## Day-to-day deploy

Merging to `main` is the deploy path:

```bash
gh pr merge --squash          # CI builds and deploys automatically
```

Watch the first minute (the `/healthz` check gates the release; a failed check
rolls back):

```bash
gh run watch --repo kcloutie/haunt          # CI status
curl -fsS https://hammerlehaunt.com/healthz # {"status":"ok"}
fly releases list -a haunt                  # newest release is "complete"
```

Manual deploy from a local tree (emergencies only; CI is the source of truth):

```bash
fly deploy --remote-only -a haunt
```

## Secrets

Secrets live in Fly, never in the repo. Names only are safe to print:

```bash
fly secrets list -a haunt
```

Set or rotate (values stream from stdin via `NAME=-`, never into argv, shell
history, or the process list):

```bash
read -rs SECRET && printf '%s' "$SECRET" | fly secrets set HAUNT_SESSION_SECRET=- -a haunt; unset SECRET
```

The canonical local mirror is `local/secrets.env` (gitignored, 0600). The app
boots with fail-fast gates: `HAUNT_PUBLIC_URL`, 16+ char `HAUNT_SESSION_SECRET`
are required outside dev, and `RESEND_API_KEY` requires `HAUNT_RESEND_FROM`.

## Logs, health, shell

```bash
fly logs -a haunt                 # tail live (Ctrl-C to stop)
fly status -a haunt               # machine state + check results
fly ssh console -a haunt          # root shell in the container
```

One-off CLI commands inside the machine need a loopback `HAUNT_ADDR` because
some subcommands force dev mode:

```bash
fly ssh console -a haunt -C "sh -c 'HAUNT_ADDR=127.0.0.1:8080 /usr/local/bin/haunt version'"
```

Promote an admin (audited). `admin` forces dev mode, which refuses the
machine's `0.0.0.0:8080` bind, so pin loopback like the backup runbook does:

```bash
fly ssh console -a haunt -C \
  "sh -c 'HAUNT_ADDR=127.0.0.1:8080 /usr/local/bin/haunt admin promote <email>'"
```

## DNS and TLS

Cloudflare records for the zone `hammerlehaunt.com` (targets from
`fly certs status -a haunt` / `fly ips list -a haunt`):

| Type | Name | Content | Proxy |
|---|---|---|---|
| A | `@` | Fly shared IPv4 | DNS only |
| AAAA | `@` | Fly IPv6 | DNS only |
| CNAME | `www` | `haunt.fly.dev` | DNS only |
| MX + TXT (SPF/DKIM) | `@`, Resend selectors | from Resend dashboard | DNS only |

Gray cloud is mandatory: Fly renews Let's Encrypt via TLS-ALPN on port 443,
which Cloudflare's proxy intercepts and breaks. Certs auto-renew; check with:

```bash
fly certs status -a haunt        # each cert should read "issued"
```

If a cert is stuck pending: confirm the record is gray cloud, wait out DNS
propagation, then `fly certs check hammerlehaunt.com -a haunt`.

## Bootstrap a new environment from zero

```bash
fly launch --no-deploy -a <app>                 # region iad
fly volumes create sqlite_data --region iad --size 1 -a <app>   # name must match fly.toml's [mounts] source
# set every secret name from `fly secrets list -a haunt` above
fly deploy --remote-only -a <app>
fly scale count 1 -a <app>
fly certs add hammerlehaunt.com -a <app>        # then fly certs check
```

Resend setup (new sending domain): create the domain with `"region": "us-east-1"`
(422 otherwise), add its MX/TXT records to Cloudflare gray-cloud, then call
`POST /domains/:id/verify` explicitly; the dashboard button alone does not poll.

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| Two machines exist | manual `fly scale` | `fly scale count 1 -a haunt`, then check DB integrity via backup |
| Cert pending / TLS errors | orange-cloud proxy or missing record | set records DNS-only, `fly certs check` |
| Deploy fails on health check | app refused to boot (missing secret) | `fly logs -a haunt`, fix secrets, redeploy |
| `database is locked` under load | writer contention | keep concurrency caps in `fly.toml`; do not add machines |
| Volume near full | old backup files on `/data` | move snapshots off-volume (see backup runbook) |
| Emails silently queued | Resend key/from mismatch | verify both secrets set together |
