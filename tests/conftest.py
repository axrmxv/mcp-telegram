from pathlib import Path

import pytest
from pydantic import SecretStr

from mcp_telegram.config import Settings
from mcp_telegram.store import Store


@pytest.fixture
def settings(tmp_path: Path) -> Settings:
    return Settings(
        _env_file=None,
        telegram_bot_token=SecretStr("12345:synthetic-test-credential"),
        telegram_channel_id="-100123456",
        database_path=tmp_path / "journal.sqlite3",
        public_base_url="https://bridge.example.com",
        oauth_issuer="https://identity.example.com/",
        oauth_jwks_url="https://identity.example.com/jwks",
        oauth_allowed_subject="owner",
    )


@pytest.fixture
def store(settings: Settings) -> Store:
    return Store(settings.database_path, settings.telegram_channel_id)
