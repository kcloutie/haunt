#!/usr/bin/env bash
# Smoke test: builds the binary, boots a dev server against a throwaway
# database, and walks the golden path with curl: health check, security
# headers, public legal pages, dev login, API create/list/cancel, and a
# database backup.
#
# Usage: scripts/smoke.sh   (exits non-zero on the first failed check)
set -euo pipefail

cd "$(dirname "$0")/.."

WORK=$(mktemp -d)
SRV_PID=""
cleanup() {
	if [[ -n "$SRV_PID" ]]; then kill "$SRV_PID" 2>/dev/null || true; fi
	rm -rf "$WORK"
}
trap cleanup EXIT

step() { printf '==> %s\n' "$1"; }
fail() {
	printf 'FAIL: %s\n' "$1" >&2
	if [[ -f "$WORK/server.log" ]]; then
		printf -- '--- server log (tail) ---\n' >&2
		tail -20 "$WORK/server.log" >&2
	fi
	exit 1
}

expect_code() { # expect_code DESC WANT ACTUAL
	if [[ "$3" != "$2" ]]; then fail "$1: got HTTP $3, want $2"; fi
	printf '    ok %s (%s)\n' "$1" "$3"
}

BIN="$WORK/haunt"
DB="$WORK/haunt.db"
JAR="$WORK/cookies.txt"

step "build"
go build -o "$BIN" ./cmd/haunt

step "seed $DB"
"$BIN" seed --db "$DB" >/dev/null

step "start dev server"
started=""
for _ in 1 2 3 4 5; do
	PORT=$(( (RANDOM % 10000) + 31000 ))
	BASE="http://127.0.0.1:$PORT"
	"$BIN" serve --dev --db "$DB" --addr "127.0.0.1:$PORT" \
		>"$WORK/server.log" 2>&1 &
	SRV_PID=$!
	for _ in $(seq 1 50); do
		if curl -sf "$BASE/healthz" >/dev/null 2>&1; then started=yes; break 2; fi
		sleep 0.1
	done
	kill "$SRV_PID" 2>/dev/null || true
	wait "$SRV_PID" 2>/dev/null || true
done
[[ -n "$started" ]] || fail "server did not become healthy on any port"

step "health check + security headers"
HDRS=$(curl -sS -D - -o /dev/null "$BASE/healthz")
grep -qi '^x-frame-options: DENY' <<<"$HDRS" || fail "missing X-Frame-Options"
grep -qi "^content-security-policy:.*frame-ancestors 'none'" <<<"$HDRS" || fail "missing frame-ancestors"
printf '    ok headers\n'

step "public legal pages reachable without a session"
CODE=$(curl -sS -o "$WORK/privacy.html" -w '%{http_code}' "$BASE/privacy")
expect_code "GET /privacy (anonymous)" 200 "$CODE"
grep -q 'id="deletion"' "$WORK/privacy.html" || fail "privacy page missing #deletion section"
CODE=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE/terms")
expect_code "GET /terms (anonymous)" 200 "$CODE"

step "dev login as smoke@example.com"
curl -sS -c "$JAR" -o /dev/null "$BASE/login/dev"
CSRF=$(awk '$6 == "haunt_csrf" {print $7}' "$JAR")
[[ -n "$CSRF" ]] || fail "no csrf cookie issued"
CODE=$(curl -sS -b "$JAR" -c "$JAR" -o /dev/null -w '%{http_code}' \
	-d "email=smoke@example.com&csrf_token=$CSRF" "$BASE/login/dev")
expect_code "POST /login/dev" 303 "$CODE"

step "API: whoami"
CODE=$(curl -sS -b "$JAR" -o "$WORK/me.json" -w '%{http_code}' \
	-H "X-CSRF-Token: $CSRF" "$BASE/api/v1/me")
expect_code "GET /api/v1/me" 200 "$CODE"
grep -q 'smoke@example.com' "$WORK/me.json" || fail "me.json missing email"

step "API: create reservation"
# The API requires acknowledging the current house-rules version on create.
CODE=$(curl -sS -b "$JAR" -o "$WORK/rules.json" -w '%{http_code}' \
	-H "X-CSRF-Token: $CSRF" "$BASE/api/v1/rules")
expect_code "GET /api/v1/rules" 200 "$CODE"
RULES_V=$(sed -n 's/.*"version":\([0-9]*\).*/\1/p' "$WORK/rules.json" | head -1)
[[ -n "$RULES_V" ]] || fail "no version in rules.json: $(cat "$WORK/rules.json")"
CODE=$(curl -sS -b "$JAR" -o "$WORK/create.json" -w '%{http_code}' \
	-H "Content-Type: application/json" -H "X-CSRF-Token: $CSRF" \
	-d "{\"start_date\":\"2030-06-01\",\"end_date\":\"2030-06-03\",\"note\":\"smoke\",\"rules_version\":$RULES_V}" \
	"$BASE/api/v1/reservations")
expect_code "POST /api/v1/reservations" 201 "$CODE"
ID=$(sed -n 's/.*"id":\([0-9]*\).*/\1/p' "$WORK/create.json" | head -1)
[[ -n "$ID" ]] || fail "no id in create response: $(cat "$WORK/create.json")"

step "API: list shows the new reservation"
CODE=$(curl -sS -b "$JAR" -o "$WORK/list.json" -w '%{http_code}' \
	-H "X-CSRF-Token: $CSRF" "$BASE/api/v1/reservations")
expect_code "GET /api/v1/reservations" 200 "$CODE"
grep -q "\"id\":$ID," "$WORK/list.json" || fail "reservation $ID not in list"

step "API: cancel it (owner may cancel pending)"
CODE=$(curl -sS -b "$JAR" -o /dev/null -w '%{http_code}' -X POST \
	-H "X-CSRF-Token: $CSRF" "$BASE/api/v1/reservations/$ID/cancel")
expect_code "POST /api/v1/reservations/$ID/cancel" 200 "$CODE"

step "backup"
"$BIN" backup --db "$DB" --to "$WORK/backup.db" >/dev/null
[[ -s "$WORK/backup.db" ]] || fail "backup file missing or empty"
printf '    ok backup written\n'

step "auth rate limit trips on the 21st begin"
for _ in $(seq 1 25); do
	CODE=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE/auth/github/begin")
	[[ "$CODE" == "429" ]] && break
done
expect_code "GET /auth/github/begin burst" 429 "$CODE"

printf '\nSMOKE OK\n'
