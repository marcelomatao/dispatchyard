-- Version 3: the leader, the one broker of a cluster that schedules. A
-- broker leads while it holds the row's lease, renewing it before
-- expires_at; once the lease runs out, another broker may take it, and
-- term goes up by one. Every write a leader makes as leader carries its
-- term, which the store checks against this row in the same transaction,
-- so a former leader's writes fail even if it was only paused. The times
-- are the database's own, so the brokers' clocks do not matter.

CREATE TABLE {{schema}}.leader (
    name       text        PRIMARY KEY CHECK (name <> ''),
    holder     text        NOT NULL CHECK (holder <> ''),
    term       bigint      NOT NULL CHECK (term > 0),
    expires_at timestamptz NOT NULL
);

-- The app role takes, renews and reads leases; a lease is never deleted, so
-- its term only goes up.
GRANT SELECT, INSERT, UPDATE ON {{schema}}.leader TO {{app}};
