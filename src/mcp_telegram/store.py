import hashlib
import sqlite3
import time
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path

from .models import BridgeError, Digest, Part, PartState, Publication, publication_state

_TRANSITIONS: dict[PartState, frozenset[PartState]] = {
    "pending": frozenset({"sending"}),
    "sending": frozenset({"sent", "failed", "unknown"}),
    "failed": frozenset({"sending"}),
    "sent": frozenset(),
    "unknown": frozenset(),
}


class Store:
    def __init__(self, path: Path, channel: str):
        path.parent.mkdir(parents=True, exist_ok=True)
        self.path = path
        with self.connect() as db:
            db.executescript("""
                PRAGMA journal_mode=WAL;
                CREATE TABLE IF NOT EXISTS metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
                CREATE TABLE IF NOT EXISTS publications (
                    id TEXT PRIMARY KEY, date TEXT NOT NULL, text TEXT NOT NULL,
                    sha TEXT NOT NULL, active INTEGER NOT NULL, created REAL NOT NULL
                );
                CREATE TABLE IF NOT EXISTS parts (
                    publication_id TEXT NOT NULL REFERENCES publications(id),
                    number INTEGER NOT NULL,
                    text TEXT NOT NULL, state TEXT NOT NULL, message_id INTEGER,
                    attempts INTEGER NOT NULL DEFAULT 0, error TEXT,
                    PRIMARY KEY(publication_id, number)
                );
                CREATE TABLE IF NOT EXISTS events (
                    id INTEGER PRIMARY KEY, publication_id TEXT NOT NULL, number INTEGER,
                    action TEXT NOT NULL, at REAL NOT NULL
                );
            """)
            db.execute("INSERT OR IGNORE INTO metadata VALUES ('channel', ?)", (channel,))
            if (
                db.execute("SELECT value FROM metadata WHERE key='channel'").fetchone()[0]
                != channel
            ):
                raise BridgeError("database_channel_mismatch")

    @contextmanager
    def connect(self) -> Iterator[sqlite3.Connection]:
        db = sqlite3.connect(self.path, timeout=5)
        db.row_factory = sqlite3.Row
        db.execute("PRAGMA foreign_keys=ON")
        db.execute("PRAGMA synchronous=FULL")
        try:
            with db:
                yield db
        finally:
            db.close()

    @staticmethod
    def event(db: sqlite3.Connection, pid: str, number: int | None, action: str) -> None:
        db.execute(
            "INSERT INTO events VALUES (NULL, ?, ?, ?, ?)", (pid, number, action, time.time())
        )

    def create(self, digest: Digest, parts: list[str], hourly_limit: int) -> bool:
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            old = db.execute(
                "SELECT * FROM publications WHERE id=?", (digest.publication_id,)
            ).fetchone()
            if old:
                if old["text"] != digest.text or old["date"] != digest.publication_date.isoformat():
                    raise BridgeError("publication_conflict")
                return False
            count = db.execute(
                "SELECT count(*) FROM publications WHERE created>?", (time.time() - 3600,)
            ).fetchone()[0]
            if count >= hourly_limit:
                raise BridgeError("publication_rate_limited")
            db.execute(
                "INSERT INTO publications VALUES (?, ?, ?, ?, 1, ?)",
                (
                    digest.publication_id,
                    digest.publication_date.isoformat(),
                    digest.text,
                    hashlib.sha256(digest.text.encode()).hexdigest(),
                    time.time(),
                ),
            )
            db.executemany(
                "INSERT INTO parts(publication_id, number, text, state) "
                "VALUES (?, ?, ?, 'pending')",
                [(digest.publication_id, i, text) for i, text in enumerate(parts, 1)],
            )
            self.event(db, digest.publication_id, None, "created")
            return True

    def status(self, pid: str) -> Publication:
        with self.connect() as db:
            row = db.execute("SELECT * FROM publications WHERE id=?", (pid,)).fetchone()
            if not row:
                raise BridgeError("publication_not_found")
            parts = [
                Part.model_validate(dict(p))
                for p in db.execute(
                    "SELECT number, state, message_id, attempts, error FROM parts "
                    "WHERE publication_id=? ORDER BY number",
                    (pid,),
                )
            ]
            status = publication_state(active=bool(row["active"]), parts=parts)
            return Publication(
                publication_id=pid,
                publication_date=row["date"],
                status=status,
                content_sha256=row["sha"],
                parts=parts,
                needs_reconciliation=status in ("unknown", "partial", "failed"),
            )

    def ping(self) -> None:
        with self.connect() as db:
            db.execute("SELECT 1 FROM publications LIMIT 1")

    def part_text(self, pid: str, number: int) -> str:
        with self.connect() as db:
            row = db.execute(
                "SELECT text FROM parts WHERE publication_id=? AND number=?", (pid, number)
            ).fetchone()
            if not row:
                raise BridgeError("part_not_found")
            return str(row[0])

    def pending(self, pid: str) -> list[tuple[int, str]]:
        with self.connect() as db:
            return [
                (r[0], r[1])
                for r in db.execute(
                    "SELECT number, text FROM parts WHERE publication_id=? "
                    "AND state='pending' ORDER BY number",
                    (pid,),
                )
            ]

    def set_part(
        self,
        pid: str,
        number: int,
        state: PartState,
        *,
        message_id: int | None = None,
        error: str | None = None,
    ) -> None:
        if state == "sent":
            if message_id is None or message_id <= 0 or error is not None:
                raise BridgeError("invalid_sent_result")
        elif message_id is not None:
            raise BridgeError("message_id_requires_sent_state")
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            row = db.execute(
                "SELECT parts.state, publications.active FROM parts "
                "JOIN publications ON publications.id=parts.publication_id "
                "WHERE publication_id=? AND number=?",
                (pid, number),
            ).fetchone()
            if not row:
                raise BridgeError("part_not_found")
            if not row["active"] or state not in _TRANSITIONS[row["state"]]:
                raise BridgeError("invalid_part_transition")
            db.execute(
                "UPDATE parts SET state=?, message_id=?, error=?, attempts=attempts+? "
                "WHERE publication_id=? AND number=?",
                (state, message_id, error, int(state == "sending"), pid, number),
            )
            self.event(db, pid, number, state if error is None else f"{state}:{error}")

    def finish(self, pid: str) -> None:
        with self.connect() as db:
            db.execute("UPDATE publications SET active=0 WHERE id=?", (pid,))
            self.event(db, pid, None, "stopped")

    def recover(self) -> None:
        """Call only under exclusive process lock, before serving or doing offline recovery."""
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            for row in db.execute("SELECT id FROM publications WHERE active=1").fetchall():
                self.event(db, row[0], None, "interrupted")
            for row in db.execute(
                "SELECT publication_id, number FROM parts WHERE state='sending'"
            ).fetchall():
                self.event(db, row[0], row[1], "unknown:interrupted")
            db.execute(
                "UPDATE parts SET state='unknown', error='interrupted' WHERE state='sending'"
            )
            db.execute("UPDATE publications SET active=0 WHERE active=1")

    def reconcile(self, pid: str, number: int, message_id: int | None) -> None:
        if message_id is not None and message_id <= 0:
            raise BridgeError("invalid_message_id")
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            row = db.execute(
                "SELECT state FROM parts WHERE publication_id=? AND number=?", (pid, number)
            ).fetchone()
            if not row or row[0] != "unknown":
                raise BridgeError("only_unknown_part_can_be_reconciled")
            db.execute(
                "UPDATE parts SET state=?, message_id=?, error=NULL "
                "WHERE publication_id=? AND number=?",
                ("sent" if message_id else "pending", message_id, pid, number),
            )
            self.event(
                db,
                pid,
                number,
                "operator_confirmed_sent" if message_id else "operator_confirmed_absent",
            )

    def prepare_resume(self, pid: str) -> None:
        with self.connect() as db:
            db.execute("BEGIN IMMEDIATE")
            row = db.execute("SELECT active FROM publications WHERE id=?", (pid,)).fetchone()
            if not row or row[0]:
                raise BridgeError("publication_missing_or_active")
            if db.execute(
                "SELECT 1 FROM parts WHERE publication_id=? AND state IN ('unknown','sending')",
                (pid,),
            ).fetchone():
                raise BridgeError("reconcile_unknown_first")
            db.execute(
                "UPDATE parts SET state='pending', error=NULL "
                "WHERE publication_id=? AND state='failed'",
                (pid,),
            )
            db.execute("UPDATE publications SET active=1 WHERE id=?", (pid,))
            self.event(db, pid, None, "operator_resume")
