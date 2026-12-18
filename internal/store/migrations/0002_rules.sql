-- House rules: one editable row whose version stamps every reservation's
-- acknowledgment. rules_version 0 means the guest never acknowledged.

CREATE TABLE rules (
  id         INTEGER PRIMARY KEY CHECK (id = 1),   -- single-row table
  body       TEXT NOT NULL,
  version    INTEGER NOT NULL DEFAULT 1,           -- bumps on every edit
  updated_at TEXT NOT NULL
);

INSERT INTO rules (id, body, version, updated_at)
VALUES (1,
  'Check-in is 3pm and check-out is 11am. Quiet hours are 10pm to 8am. No fires in the fire pit after dark, and please lock the cottage whenever you leave.',
  1, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'));

ALTER TABLE reservations ADD COLUMN rules_version INTEGER NOT NULL DEFAULT 0;
