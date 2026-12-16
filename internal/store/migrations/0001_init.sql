-- Initial schema. See docs/build-plan.md, Data model.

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
