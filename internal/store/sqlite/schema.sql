-- The SQLite store's schema, version 1. Open runs this on every start, so
-- each statement must be safe to run again on a file that already has it.

CREATE TABLE IF NOT EXISTS schema_version (
  id      INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL
) STRICT;

INSERT INTO schema_version (id, version) VALUES (1, 1) ON CONFLICT (id) DO NOTHING;

-- One row per event. body is the event's canonical encoding and the only copy
-- of its fields; customer, seq and hash repeat what is in it so they can be
-- queried, and Read checks that they agree.
CREATE TABLE IF NOT EXISTS events (
  customer TEXT    NOT NULL,
  seq      INTEGER NOT NULL CHECK (seq >= 1),
  hash     BLOB    NOT NULL CHECK (length(hash) = 32),
  body     BLOB    NOT NULL,
  PRIMARY KEY (customer, seq)
) STRICT;
