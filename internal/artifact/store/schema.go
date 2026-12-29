package store

// Every change to the schema is a new entry. Entries that shipped are never edited.
var migrations = []string{`
CREATE TABLE settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) STRICT;

-- The unit of ownership. Bytes are shared between versions inside a space, never across spaces.
CREATE TABLE spaces (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	created_at TEXT NOT NULL
) STRICT;

-- Whoever can do something: a person, an agent that acts for a person, or a service such as a backup.
CREATE TABLE principals (
	id          TEXT PRIMARY KEY,
	kind        TEXT NOT NULL,                     -- person, agent or service
	name        TEXT NOT NULL,
	login       TEXT UNIQUE,                       -- people only: what the sign-in in front of us calls them
	acts_for    TEXT REFERENCES principals (id),   -- agents and services: never allowed more than this person
	created_at  TEXT NOT NULL,
	disabled_at TEXT
) STRICT;

CREATE TABLE grants (
	principal_id TEXT NOT NULL REFERENCES principals (id),
	space_id     TEXT NOT NULL REFERENCES spaces (id),
	role         TEXT NOT NULL,                    -- reader, editor or owner
	created_at   TEXT NOT NULL,
	PRIMARY KEY (principal_id, space_id)
) STRICT;

CREATE TABLE tokens (
	id           TEXT PRIMARY KEY,
	hash         TEXT NOT NULL UNIQUE,             -- SHA-256 of the token; the token itself is shown once
	principal_id TEXT NOT NULL REFERENCES principals (id),
	space_id     TEXT NOT NULL REFERENCES spaces (id),
	scopes       TEXT NOT NULL,                    -- space separated: read publish admin backup
	created_at   TEXT NOT NULL,
	last_used_at TEXT,
	revoked_at   TEXT
) STRICT;

-- Bytes, named by the digest of their complete content: 'sha256:...'. The name says nothing about how they are
-- stored, and no table holds a path, so chunked, packed or remote bytes can be added without touching history.
CREATE TABLE objects (
	space_id   TEXT NOT NULL REFERENCES spaces (id),
	digest     TEXT NOT NULL,
	size       INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (space_id, digest)
) STRICT;

-- Files a purge still has to delete. Written together with the purge, so a crash can't leave them behind.
CREATE TABLE removals (
	space_id TEXT NOT NULL,
	digest   TEXT NOT NULL,
	PRIMARY KEY (space_id, digest)
) STRICT;

CREATE TABLE items (
	id         TEXT PRIMARY KEY,                   -- random, permanent, never used again
	space_id   TEXT NOT NULL REFERENCES spaces (id),
	title      TEXT NOT NULL,
	latest     INTEGER NOT NULL,                   -- the newest version
	revision   INTEGER NOT NULL,                   -- goes up with every change, also of the title or the trash
	created_by TEXT NOT NULL REFERENCES principals (id),
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	trashed_at TEXT,
	UNIQUE (id, space_id)                          -- so that whatever points at one can't be in another space
) STRICT;
CREATE INDEX items_updated ON items (space_id, updated_at DESC, id);

-- Never changed after it is written. Only a purge empties one, and leaves the row as a marker.
CREATE TABLE versions (
	item_id    TEXT NOT NULL REFERENCES items (id),
	number     INTEGER NOT NULL,
	digest     TEXT NOT NULL,                      -- over the sorted list of files; see Digest
	entry      TEXT NOT NULL,                      -- the file to open first, or '' to list them
	size       INTEGER NOT NULL,
	note       TEXT NOT NULL,
	made_by    TEXT NOT NULL REFERENCES principals (id),
	made_with  TEXT NOT NULL,                      -- JSON the client says about itself: tool, thread, repository
	recipe     TEXT NOT NULL,                      -- how to make it again, in words for an agent that knows nothing about it
	created_at TEXT NOT NULL,
	purged_at  TEXT,
	PRIMARY KEY (item_id, number)
) STRICT;

-- Keys that callers give to what they publish, for a week, so that a retry doesn't publish twice.
CREATE TABLE requests (
	principal_id TEXT NOT NULL,
	request      TEXT NOT NULL,
	item_id      TEXT NOT NULL,
	made_at      TEXT NOT NULL,
	PRIMARY KEY (principal_id, request)
) STRICT;

CREATE TABLE version_files (
	item_id  TEXT NOT NULL,
	number   INTEGER NOT NULL,
	path     TEXT NOT NULL,
	space_id TEXT NOT NULL,
	digest   TEXT NOT NULL,
	size     INTEGER NOT NULL,
	type     TEXT NOT NULL,
	PRIMARY KEY (item_id, number, path),
	FOREIGN KEY (item_id, number) REFERENCES versions (item_id, number),
	FOREIGN KEY (item_id, space_id) REFERENCES items (id, space_id),
	FOREIGN KEY (space_id, digest) REFERENCES objects (space_id, digest)
) STRICT;
CREATE INDEX version_files_object ON version_files (space_id, digest);

-- What a version was made from, and how that looked then.
CREATE TABLE sources (
	item_id  TEXT NOT NULL,
	number   INTEGER NOT NULL,
	position INTEGER NOT NULL,
	kind     TEXT NOT NULL,                        -- artifact, file or web; later also a file in a cloud
	ref      TEXT NOT NULL,                        -- an artifact's id, MACHINE:/PATH, or an address
	state    TEXT NOT NULL,                        -- its version, the digest of the file, or when it was read
	name     TEXT NOT NULL,
	PRIMARY KEY (item_id, number, position),
	FOREIGN KEY (item_id, number) REFERENCES versions (item_id, number)
) STRICT;
CREATE INDEX sources_ref ON sources (kind, ref);

-- How sources outside look now, as last reported by a program that can see them. An empty state: it is gone.
CREATE TABLE source_states (
	space_id TEXT NOT NULL,
	kind     TEXT NOT NULL,
	ref      TEXT NOT NULL,
	state    TEXT NOT NULL,
	seen_at  TEXT NOT NULL,
	PRIMARY KEY (space_id, kind, ref)
) STRICT;

-- What people want changed. A program takes one, passes it to the agent that made the artifact, and the version that
-- answers it closes it.
CREATE TABLE asks (
	id          TEXT PRIMARY KEY,
	space_id    TEXT NOT NULL REFERENCES spaces (id),
	item_id     TEXT NOT NULL,
	version     INTEGER NOT NULL,                  -- the one they were looking at
	asked_by    TEXT NOT NULL REFERENCES principals (id),
	asked_at    TEXT NOT NULL,
	text        TEXT NOT NULL,
	state       TEXT NOT NULL,                     -- open, taken, done or declined
	taken_by    TEXT REFERENCES principals (id),
	place       TEXT NOT NULL DEFAULT '',          -- where it is being worked on, such as a thread
	answer      TEXT NOT NULL DEFAULT '',
	answered_in INTEGER,                           -- the version that answers it
	changed_at  TEXT NOT NULL,
	FOREIGN KEY (item_id, space_id) REFERENCES items (id, space_id),
	FOREIGN KEY (item_id, version) REFERENCES versions (item_id, number),
	FOREIGN KEY (item_id, answered_in) REFERENCES versions (item_id, number)
) STRICT;
CREATE INDEX asks_open ON asks (space_id, state, asked_at);
CREATE INDEX asks_item ON asks (item_id, asked_at);

-- What changed in a space, in order, without gaps, for good. Sync, audit and backup all read this. Each entry holds the hash
-- of the one before it, so a changed or missing one shows. It holds ids only; what could be personal is in
-- event_details, of which it has a salted hash. A purge deletes the details and the log still adds up.
CREATE TABLE events (
	space_id    TEXT NOT NULL,
	seq         INTEGER NOT NULL,
	at          TEXT NOT NULL,
	actor_id    TEXT NOT NULL,
	for_id      TEXT NOT NULL,                     -- the person the actor acted for, or the actor again
	action      TEXT NOT NULL,
	item_id     TEXT NOT NULL,
	version     INTEGER NOT NULL,
	detail_hash TEXT NOT NULL,
	hash        TEXT NOT NULL,
	PRIMARY KEY (space_id, seq)
) STRICT;
CREATE INDEX events_item ON events (item_id, seq);

CREATE TABLE event_details (
	space_id TEXT NOT NULL,
	seq      INTEGER NOT NULL,
	salt     TEXT NOT NULL,
	detail   TEXT NOT NULL,                        -- JSON
	PRIMARY KEY (space_id, seq)
) STRICT;

-- What changed nothing: who opened what, who was refused, backups. Personal and plenty, so it is kept for 90 days only.
CREATE TABLE accesses (
	id       INTEGER PRIMARY KEY,
	space_id TEXT NOT NULL,
	at       TEXT NOT NULL,
	actor_id TEXT NOT NULL,
	for_id   TEXT NOT NULL,
	action   TEXT NOT NULL,
	item_id  TEXT NOT NULL,
	version  INTEGER NOT NULL,
	detail   TEXT NOT NULL
) STRICT;
CREATE INDEX accesses_at ON accesses (at);
CREATE INDEX accesses_action ON accesses (space_id, action, at);
`, `
-- The newest version of each artifact that a person has opened, so that the start page can say what is new for them.
CREATE TABLE looks (
	person_id TEXT NOT NULL REFERENCES principals (id),
	item_id   TEXT NOT NULL REFERENCES items (id),
	version   INTEGER NOT NULL,
	at        TEXT NOT NULL,
	PRIMARY KEY (person_id, item_id)
) STRICT;
INSERT INTO looks SELECT a.actor_id, a.item_id, max(a.version), max(a.at) FROM accesses a
	JOIN principals p ON p.id = a.actor_id AND p.kind = 'person' JOIN items i ON i.id = a.item_id
	WHERE a.action = 'open' GROUP BY a.actor_id, a.item_id;
`, `
-- Whoever published an old version again. made_by stays the one who made it, because the recipe is still their words.
ALTER TABLE versions ADD COLUMN brought_by TEXT REFERENCES principals (id);
`, `
-- Empty dates grandfather existing links and existing trash.
ALTER TABLE items ADD COLUMN expires_at TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN lifetime_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN delete_at TEXT NOT NULL DEFAULT '';
ALTER TABLE versions ADD COLUMN from_trash INTEGER NOT NULL DEFAULT 0;
`, `
-- One row per start. Forgetting a key leaves its starts counting against the network allowance.
CREATE TABLE work (
    id TEXT PRIMARY KEY,
    key TEXT NOT NULL,
    attempt INTEGER NOT NULL,
    started INTEGER NOT NULL,
    latest INTEGER NOT NULL,
    ended INTEGER,
    pending INTEGER NOT NULL,
    record TEXT,
    UNIQUE(key, attempt)
) STRICT;
CREATE UNIQUE INDEX work_latest ON work(key) WHERE latest;
CREATE INDEX work_started ON work(started);
`, `
CREATE TABLE task_runs (
 id TEXT PRIMARY KEY, scope TEXT NOT NULL, key TEXT NOT NULL, task TEXT NOT NULL,
 started INTEGER NOT NULL, ended INTEGER, parent TEXT UNIQUE, record TEXT NOT NULL,
 input TEXT, answer TEXT, UNIQUE(scope,key)
) STRICT;
CREATE INDEX task_day ON task_runs(task,started);
CREATE INDEX task_due ON task_runs(ended);
`}
