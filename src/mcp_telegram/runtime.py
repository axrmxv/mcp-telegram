"""Shared resource ownership for the HTTP server and offline operator commands."""

import logging
from collections.abc import AsyncIterator, Iterator
from contextlib import asynccontextmanager, contextmanager

import httpx
from mcp.server.auth.provider import AccessToken
from pydantic import ValidationError

from .auth import OAuthVerifier
from .config import Settings
from .lock import ProcessLock
from .models import BridgeError
from .service import Publisher
from .store import Store
from .telegram import Telegram


def configure_logging() -> None:
    # HTTP client logs can contain the Telegram credential in the request URL.
    logging.basicConfig(level=logging.WARNING, format="%(levelname)s %(name)s %(message)s")
    for name in ("httpx", "httpcore", "mcp", "uvicorn.access"):
        logging.getLogger(name).setLevel(logging.CRITICAL + 1)


def load_settings() -> Settings:
    try:
        return Settings()  # type: ignore[call-arg]
    except ValidationError:
        raise SystemExit(
            "Invalid configuration. Check required .env fields; values hidden."
        ) from None


@contextmanager
def open_store(settings: Settings) -> Iterator[Store]:
    """Exclusive owner only: recover interrupted work before using the journal."""
    with ProcessLock(settings.database_path.with_suffix(".lock")):
        store = Store(settings.database_path, settings.telegram_channel_id)
        store.recover()
        yield store


def http_client(transport: httpx.AsyncBaseTransport | None = None) -> httpx.AsyncClient:
    return httpx.AsyncClient(
        timeout=httpx.Timeout(10, connect=5),
        follow_redirects=False,
        trust_env=False,
        limits=httpx.Limits(max_connections=4),
        transport=transport,
    )


def make_publisher(store: Store, settings: Settings, client: httpx.AsyncClient) -> Publisher:
    return Publisher(
        store,
        Telegram(
            client, settings.telegram_bot_token.get_secret_value(), settings.telegram_channel_id
        ),
        hourly_limit=settings.publications_per_hour,
    )


class Runtime:
    """Create resources at startup, stop deliveries before closing the HTTP client."""

    def __init__(self, settings: Settings, transport: httpx.AsyncBaseTransport | None = None):
        self.settings = settings
        self.transport = transport
        self._publisher: Publisher | None = None
        self._verifier: OAuthVerifier | None = None

    @property
    def publisher(self) -> Publisher:
        if self._publisher is None:
            raise BridgeError("service_not_ready")
        return self._publisher

    async def verify_token(self, token: str) -> AccessToken | None:
        if self._verifier is None:
            return None
        return await self._verifier.verify_token(token)

    @asynccontextmanager
    async def run(self) -> AsyncIterator[None]:
        with open_store(self.settings) as store:
            async with http_client(self.transport) as client:
                publisher = make_publisher(store, self.settings, client)
                self._publisher = publisher
                self._verifier = OAuthVerifier(self.settings, client)
                try:
                    yield
                finally:
                    self._publisher = None
                    self._verifier = None
                    await publisher.close()
