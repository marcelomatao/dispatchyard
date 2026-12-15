-- Dispatchyard's Postgres schema, version 1. Setup runs it as the owner role,
-- in one transaction, with {{schema}} and {{app}} replaced by the quoted names
-- of the schema and of the role the store connects as.

CREATE TABLE {{schema}}.schema_version (
    version integer PRIMARY KEY
);
INSERT INTO {{schema}}.schema_version (version) VALUES (1);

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

-- The app role reads and appends, nothing more: the database itself refuses
-- its UPDATE, DELETE and TRUNCATE.
GRANT USAGE ON SCHEMA {{schema}} TO {{app}};
GRANT SELECT ON {{schema}}.schema_version TO {{app}};
GRANT SELECT, INSERT ON {{schema}}.events TO {{app}};
