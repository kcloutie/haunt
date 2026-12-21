-- Facebook login: widen the oauth_identities provider CHECK to admit
-- 'facebook'. SQLite cannot alter a column constraint in place, so the table
-- is rebuilt and its rows copied over.

CREATE TABLE oauth_identities_new (
  provider  TEXT NOT NULL CHECK (provider IN ('google','entra','github','dev','facebook')),
  subject   TEXT NOT NULL,
  user_id   INTEGER NOT NULL REFERENCES users(id),
  PRIMARY KEY (provider, subject)
);

INSERT INTO oauth_identities_new SELECT provider, subject, user_id FROM oauth_identities;

DROP TABLE oauth_identities;

ALTER TABLE oauth_identities_new RENAME TO oauth_identities;
