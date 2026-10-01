import asyncio
import logging
from collections.abc import Awaitable, Callable
from typing import Protocol

from .formatting import split_text
from .models import BridgeError, Digest, Publication
from .store import Store
from .telegram import SendFailure

logger = logging.getLogger("bridge")


class Sender(Protocol):
    async def send(self, text: str) -> int: ...


class Publisher:
    def __init__(
        self,
        store: Store,
        telegram: Sender,
        *,
        hourly_limit: int = 6,
        sleep: Callable[[float], Awaitable[None]] = asyncio.sleep,
    ):
        self.store = store
        self.telegram = telegram
        self.hourly_limit = hourly_limit
        self.sleep = sleep
        self.serial = asyncio.Lock()
        self.tasks: set[asyncio.Task[None]] = set()
        self._closed = False

    async def publish(self, digest: Digest) -> Publication:
        if self._closed:
            raise BridgeError("service_stopping")
        # The insert and idempotency check commit before any network operation.
        if self.store.create(digest, split_text(digest.text), self.hourly_limit):
            task = asyncio.create_task(self.deliver(digest.publication_id))
            self.tasks.add(task)
            task.add_done_callback(self.tasks.discard)
            await asyncio.shield(task)
        return self.store.status(digest.publication_id)

    async def deliver(self, pid: str) -> None:
        try:
            async with self.serial:
                for number, text in self.store.pending(pid):
                    if not await self._deliver_part(pid, number, text):
                        return
                    await self.sleep(1.1)
        except asyncio.CancelledError:
            self.mark_interrupted(pid)
            raise
        except Exception:
            # Never log exceptions: HTTP exceptions may contain the Telegram bot token.
            logger.error("delivery_internal_error; inspect publication journal")
            self.mark_interrupted(pid)
        finally:
            try:
                self.store.finish(pid)
            except Exception:
                logger.error("journal_unavailable; restart and reconcile before resuming")

    async def _deliver_part(self, pid: str, number: int, text: str) -> bool:
        for attempt in range(3):
            self.store.set_part(pid, number, "sending")
            try:
                mid = await self.telegram.send(text)
            except SendFailure as error:
                self.store.set_part(pid, number, error.outcome, error=error.code)
                if error.outcome == "failed" and error.retry_after is not None and attempt < 2:
                    await self.sleep(max(error.retry_after, 2**attempt))
                    continue
                return False
            self.store.set_part(pid, number, "sent", message_id=mid)
            return True
        return False  # Attempts exhausted; every failure is already journaled.

    def mark_interrupted(self, pid: str) -> None:
        try:
            for part in self.store.status(pid).parts:
                if part.state == "sending":
                    self.store.set_part(pid, part.number, "unknown", error="interrupted")
        except Exception:
            logger.error("journal_unavailable; restart required")

    async def close(self) -> None:
        self._closed = True
        tasks = tuple(self.tasks)
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
