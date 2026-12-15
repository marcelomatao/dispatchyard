-- Version 1 of Dispatchyard's Postgres schema: the version table and the
-- log. Setup runs each migration once, as the owner role, in its own
-- transaction, with {{schema}} and {{app}} replaced by the quoted names of the
-- schema and of the role the store connects as, and records its version in
-- schema_version.

CREATE TABLE {{schema}}.schema_version (
    version integer PRIMARY KEY
);

-- The log: one row per event and one sequence per customer. body holds the
-- event's canonical bytes, which are the record; the other columns are copies
-- of its fields for queries.
CREATE TABLE {{schema}}.events (
    customer text        NOT NULL CHECK (customer <> ''),
    seq      bigint      NOT NULL CHECK (seq >= 1),
    id       text        NOT NULL,
    type     text        NOT NULL,
    time     timestamptz NOT NULL,
    hash     bytea       NOT NULL,
    body     bytea       NOT NULL,
    PRIMARY KEY (customer, seq)
);

-- Customer isolation: a transaction sees and writes only the rows of the
-- customer it names with set_config('dispatchyard.customer', id, true), and
-- with none named it sees nothing. FORCE binds the owner too; only a superuser
-- or a role with BYPASSRLS escapes it, and the store refuses to run as either.
ALTER TABLE {{schema}}.events ENABLE ROW LEVEL SECURITY;
ALTER TABLE {{schema}}.events FORCE ROW LEVEL SECURITY;
CREATE POLICY customer_isolation ON {{schema}}.events
    USING (customer = NULLIF(current_setting('dispatchyard.customer', true), ''))
    WITH CHECK (customer = NULLIF(current_setting('dispatchyard.customer', true), ''));

-- The app role reads and appends, nothing more: the database itself refuses
-- its UPDATE, DELETE and TRUNCATE.
GRANT USAGE ON SCHEMA {{schema}} TO {{app}};
GRANT SELECT ON {{schema}}.schema_version TO {{app}};
GRANT SELECT, INSERT ON {{schema}}.events TO {{app}};
