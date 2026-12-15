-- Version 1 of the SQLite store's schema: the version table and the log.
-- Open runs each migration once, in its own transaction, and records its
-- version in schema_version.

CREATE TABLE schema_version (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL
) STRICT;

-- One row per event. body is the event's canonical encoding and the only copy
-- of its fields; customer, seq and hash repeat what is in it so they can be
-- queried, and Read checks that they agree.
CREATE TABLE events (
  customer TEXT    NOT NULL,
  seq      INTEGER NOT NULL CHECK (seq >= 1),
  hash     BLOB    NOT NULL CHECK (length(hash) = 32),
  body     BLOB    NOT NULL,
  PRIMARY KEY (customer, seq)
) STRICT;
