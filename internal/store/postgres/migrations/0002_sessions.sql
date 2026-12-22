-- Version 2: people's sign-in sessions in cluster mode, so a restart or a
-- second broker keeps them. A session is sign-in state, not a record of what
-- happened, so it is not in the log: it is changed on every request and
-- deleted on sign-out. key is the SHA-256 of the session cookie's random
-- id, in hex, never the id itself, so a copy of the table lets no one in. A
-- session belongs to a person, not to a customer, as people's roles do, so
-- the table has no customer column and no row-level security.

CREATE TABLE {{schema}}.sessions (
    key            text        PRIMARY KEY CHECK (key ~ '^[0-9a-f]{64}$'),
    subject        text        NOT NULL CHECK (subject <> ''),
    issuer         text        NOT NULL CHECK (issuer <> ''),
    email          text        NOT NULL,
    email_verified boolean     NOT NULL,
    groups         text[]      NOT NULL,
    auth_time      timestamptz NOT NULL,
    created        timestamptz NOT NULL,
    last_seen      timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    form_token     text        NOT NULL
);

-- Expired sessions are cleared by expires_at.
CREATE INDEX sessions_expires_at ON {{schema}}.sessions (expires_at);

-- The app role starts, reads, touches and ends sessions.
GRANT SELECT, INSERT, UPDATE, DELETE ON {{schema}}.sessions TO {{app}};
