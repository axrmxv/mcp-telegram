CREATE TABLE IF NOT EXISTS metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS voice_attempts (created REAL NOT NULL);
CREATE TABLE IF NOT EXISTS voice_transcripts (cache_key TEXT PRIMARY KEY, transcript TEXT NOT NULL, created REAL NOT NULL, expires REAL NOT NULL);
CREATE TABLE IF NOT EXISTS message_ops (
 id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, state TEXT NOT NULL,
 revision INTEGER NOT NULL, payload TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS transfer_claims (
 operation_id TEXT PRIMARY KEY REFERENCES message_ops(id), created REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS transfer_claims_created ON transfer_claims(created);
CREATE TABLE IF NOT EXISTS publications (id TEXT PRIMARY KEY, date TEXT NOT NULL, text TEXT NOT NULL, sha TEXT NOT NULL, active INTEGER NOT NULL, created REAL NOT NULL,
 channel TEXT NOT NULL DEFAULT '', target_chat_id TEXT NOT NULL DEFAULT '', message_thread_id INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS parts (publication_id TEXT NOT NULL REFERENCES publications(id), number INTEGER NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL, message_id INTEGER, attempts INTEGER NOT NULL DEFAULT 0, error TEXT, PRIMARY KEY(publication_id, number));
CREATE TABLE IF NOT EXISTS events (id INTEGER PRIMARY KEY, publication_id TEXT NOT NULL, number INTEGER, action TEXT NOT NULL, at REAL NOT NULL);
CREATE TABLE IF NOT EXISTS articles (
    id TEXT PRIMARY KEY,
    channel TEXT NOT NULL,
    sha TEXT NOT NULL,
    format_version INTEGER NOT NULL,
    created REAL NOT NULL,
    revision INTEGER NOT NULL DEFAULT 0,
    stage TEXT NOT NULL CHECK (stage IN ('telegraph', 'telegram')),
    state TEXT NOT NULL CHECK (state IN ('pending', 'publishing', 'failed', 'needs_review', 'published')),
    article_path TEXT NOT NULL DEFAULT '',
    article_url TEXT NOT NULL DEFAULT '',
    message_id INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    message_thread_id INTEGER NOT NULL DEFAULT 0,
    CHECK ((format_version = 2 AND stage = 'telegram' AND article_path = '' AND article_url = '') OR
           (stage = 'telegraph' AND ((article_path = '' AND article_url = '') OR (article_path <> '' AND article_url <> ''))) OR
           (stage = 'telegram' AND article_path <> '' AND article_url <> '')),
    CHECK ((state = 'published' AND stage = 'telegram' AND message_id > 0) OR
           (state <> 'published' AND message_id = 0))
);
CREATE TABLE IF NOT EXISTS reviews (
 id TEXT PRIMARY KEY, original_payload TEXT NOT NULL, payload TEXT NOT NULL,
 editor INTEGER NOT NULL CHECK(editor > 0), token TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL CHECK(state IN ('preparing','pending','delivery_unknown','approved','rejected')),
 revision INTEGER NOT NULL DEFAULT 1, control_message_id INTEGER NOT NULL DEFAULT 0,
 finished INTEGER NOT NULL DEFAULT 0, created REAL NOT NULL,
 channel TEXT NOT NULL DEFAULT '', message_thread_id INTEGER NOT NULL DEFAULT 0,
 image_file_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS review_edits (
 editor INTEGER PRIMARY KEY, review_id TEXT NOT NULL REFERENCES reviews(id), token TEXT NOT NULL,
 field TEXT NOT NULL CHECK(field IN ('post','instruction','image')), prompt_id INTEGER NOT NULL CHECK(prompt_id > 0)
);
CREATE TABLE IF NOT EXISTS review_rewrites (
 editor INTEGER NOT NULL CHECK(editor > 0), message_id INTEGER NOT NULL CHECK(message_id > 0),
 review_id TEXT NOT NULL REFERENCES reviews(id), token TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('running','applied','failed','interrupted')),
 error TEXT NOT NULL DEFAULT '', created REAL NOT NULL,
 PRIMARY KEY(editor, message_id)
);
CREATE TABLE IF NOT EXISTS article_media_messages (
 publication_id TEXT PRIMARY KEY REFERENCES articles(id), message_ids TEXT NOT NULL,
 album_size INTEGER NOT NULL CHECK(album_size BETWEEN 2 AND 10)
);
CREATE TABLE IF NOT EXISTS editor_models (
 editor INTEGER PRIMARY KEY CHECK(editor > 0), model_id TEXT NOT NULL
);
