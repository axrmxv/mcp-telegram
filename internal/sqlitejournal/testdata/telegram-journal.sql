-- Synthetic journal built from the unmodified schema at 1382d9d.
BEGIN TRANSACTION;
CREATE TABLE IF NOT EXISTS metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS publications (id TEXT PRIMARY KEY, date TEXT NOT NULL, text TEXT NOT NULL, sha TEXT NOT NULL, active INTEGER NOT NULL, created REAL NOT NULL);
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
CREATE TABLE IF NOT EXISTS editor_models (
 editor INTEGER PRIMARY KEY CHECK(editor > 0), model_id TEXT NOT NULL
);
INSERT INTO metadata VALUES('channel','-1000123456789');
INSERT INTO articles VALUES
 ('old','-1000123456789','cba06b5736faf67e54b07b561eae94395e774c517a7d910a54369e1263ccfbd4',1,10,2,'telegram','published','Archive-12-01','https://telegra.ph/Archive-12-01',21,''),
 ('draft','-1000123456789','674457f518eaeff6a9a2effbb68800588fd48d35c563746403694e0095fc218d',2,20,1,'telegram','pending','','',0,''),
 ('sent','-1000123456789','d40221fc75d8067c759351eb6eddc8d48557f2e30cc1f57b77859a501f92d9d4',2,30,2,'telegram','published','','',22,''),
 ('interrupted','-1000123456789','5b12b2656311fc714e58979c7cac26aa768deba368fcf378b62a0dc2e2315a18',2,40,1,'telegram','publishing','','',0,'');
INSERT INTO reviews VALUES
 ('draft','{"publication_id":"draft","announcement":"original","image_url":"https://example.org/photo.jpg"}','{"publication_id":"draft","announcement":"corrected","image_url":"https://example.org/photo.jpg"}',123,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','pending',2,51,0,20,'reviewed-photo'),
 ('sent','{"publication_id":"sent","announcement":"published"}','{"publication_id":"sent","announcement":"published"}',123,'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','approved',1,52,1,30,''),
 ('unreserved','{"publication_id":"unreserved","announcement":"preview"}','{"publication_id":"unreserved","announcement":"preview"}',123,'cccccccccccccccccccccccccccccccc','preparing',1,0,0,50,'');
INSERT INTO review_edits VALUES(123,'draft','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','post',53);
INSERT INTO publications VALUES('daily','2026-01-02','front back','e3a93be4514ce0095acfe7291d029b129102c70a3b10e1044fd13061df40cedd',1,60);
INSERT INTO parts VALUES
 ('daily',1,'front ','sent',23,1,NULL),
 ('daily',2,'back','sending',NULL,1,NULL);
INSERT INTO events VALUES
 (1,'draft',NULL,'review_edited_post',20),
 (2,'sent',NULL,'review_approved',30),
 (3,'interrupted',NULL,'article_telegram_started',40),
 (4,'daily',2,'sending',60);
COMMIT;
