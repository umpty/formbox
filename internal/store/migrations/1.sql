CREATE TABLE forms (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  key TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  sites TEXT NOT NULL DEFAULT '[]',
  thanks TEXT NOT NULL DEFAULT '',
  recipients TEXT NOT NULL DEFAULT '[]',
  hook TEXT NOT NULL DEFAULT '',
  hook_secret TEXT NOT NULL DEFAULT '',
  hook_internal INTEGER NOT NULL DEFAULT 0,
  keep_days INTEGER NOT NULL,
  keep_address INTEGER NOT NULL DEFAULT 0,
  uploads INTEGER NOT NULL DEFAULT 0,
  judge_text INTEGER NOT NULL DEFAULT 1,
  words TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL,
  summary_tick INTEGER,
  deleted INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE entries (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT NOT NULL UNIQUE,
  form_id INTEGER NOT NULL REFERENCES forms (id) ON DELETE CASCADE,
  received_at INTEGER NOT NULL,
  tick INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('new', 'done', 'suspected')),
  title TEXT NOT NULL,
  excerpt TEXT NOT NULL,
  fields TEXT NOT NULL,
  folded TEXT NOT NULL,
  clues TEXT NOT NULL DEFAULT '[]',
  address TEXT NOT NULL DEFAULT '',
  site TEXT NOT NULL DEFAULT '',
  digest BLOB NOT NULL,
  copies INTEGER NOT NULL DEFAULT 1,
  unsaid INTEGER NOT NULL DEFAULT 0,
  files INTEGER NOT NULL DEFAULT 0,
  room INTEGER NOT NULL
) STRICT;

CREATE INDEX entries_form ON entries (form_id, id);
CREATE INDEX entries_state ON entries (state, id);
CREATE INDEX entries_form_state ON entries (form_id, state, id);
CREATE INDEX entries_tick ON entries (form_id, tick);
CREATE INDEX entries_digest ON entries (form_id, digest, tick);
CREATE INDEX entries_unsaid ON entries (form_id) WHERE unsaid = 1;

CREATE TABLE files (
  entry_id INTEGER NOT NULL REFERENCES entries (id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  field TEXT NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  size INTEGER NOT NULL,
  content BLOB NOT NULL,
  PRIMARY KEY (entry_id, position)
) STRICT;

CREATE TABLE deliveries (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT NOT NULL UNIQUE,
  form_id INTEGER NOT NULL REFERENCES forms (id) ON DELETE CASCADE,
  entry_id INTEGER REFERENCES entries (id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('mail', 'hook')),
  target TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting', 'sent', 'failed')),
  attempts INTEGER NOT NULL DEFAULT 0,
  next_at INTEGER NOT NULL,
  last_at INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  tick INTEGER NOT NULL
) STRICT;

CREATE INDEX deliveries_entry ON deliveries (entry_id);
CREATE INDEX deliveries_due ON deliveries (kind, form_id, next_at) WHERE state = 'waiting';
CREATE INDEX deliveries_trouble ON deliveries (state, attempts) WHERE state <> 'sent';
CREATE INDEX deliveries_summary ON deliveries (tick) WHERE entry_id IS NULL;

CREATE TABLE refusals (
  form_id INTEGER NOT NULL REFERENCES forms (id) ON DELETE CASCADE,
  reason TEXT NOT NULL,
  count INTEGER NOT NULL,
  last_at INTEGER NOT NULL,
  PRIMARY KEY (form_id, reason)
) STRICT, WITHOUT ROWID;

CREATE TABLE holdings (
  form_id INTEGER NOT NULL REFERENCES forms (id) ON DELETE CASCADE,
  state TEXT NOT NULL,
  count INTEGER NOT NULL,
  size INTEGER NOT NULL,
  PRIMARY KEY (form_id, state)
) STRICT, WITHOUT ROWID;

CREATE TRIGGER entries_added AFTER INSERT ON entries BEGIN
  INSERT INTO holdings (form_id, state, count, size) VALUES (NEW.form_id, NEW.state, 1, NEW.room)
    ON CONFLICT DO UPDATE SET count = count + 1, size = size + excluded.size;
END;

CREATE TRIGGER entries_moved AFTER UPDATE OF state ON entries WHEN OLD.state <> NEW.state BEGIN
  UPDATE holdings SET count = count - 1, size = size - OLD.room WHERE form_id = OLD.form_id AND state = OLD.state;
  INSERT INTO holdings (form_id, state, count, size) VALUES (NEW.form_id, NEW.state, 1, NEW.room)
    ON CONFLICT DO UPDATE SET count = count + 1, size = size + excluded.size;
END;

CREATE TRIGGER entries_removed AFTER DELETE ON entries BEGIN
  UPDATE holdings SET count = count - 1, size = size - OLD.room WHERE form_id = OLD.form_id AND state = OLD.state;
END;

CREATE TABLE account (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  password TEXT NOT NULL
) STRICT;

CREATE TABLE sessions (
  hash BLOB PRIMARY KEY,
  created_at INTEGER NOT NULL,
  seen_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE clock (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  tick INTEGER NOT NULL,
  wall INTEGER NOT NULL
) STRICT;

INSERT INTO clock (id, tick, wall) VALUES (1, 0, 0);
