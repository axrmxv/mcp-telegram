from pathlib import Path
from urllib.parse import urlsplit

from pydantic import Field, SecretStr, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_file=".env", extra="ignore", hide_input_in_errors=True)
    telegram_bot_token: SecretStr = Field(min_length=20)
    telegram_channel_id: str = Field(pattern=r"^-100[0-9]+$")
    database_path: Path = Path("data/publications.sqlite3")
    public_base_url: str
    oauth_issuer: str
    oauth_jwks_url: str
    oauth_allowed_subject: str = Field(min_length=1)
    oauth_scope: str = Field(default="digest:publish", pattern=r"^[a-zA-Z0-9:_-]+$")
    calls_per_minute: int = Field(default=60, ge=1, le=600)
    publications_per_hour: int = Field(default=6, ge=1, le=100)

    @property
    def resource_url(self) -> str:
        return self.public_base_url + "/mcp"

    @field_validator("public_base_url", "oauth_issuer", "oauth_jwks_url")
    @classmethod
    def https_url(cls, value: str) -> str:
        parsed = urlsplit(value)
        if (
            parsed.scheme != "https"
            or not parsed.hostname
            or parsed.username
            or parsed.password
            or parsed.query
            or parsed.fragment
        ):
            raise ValueError("https_url_required")
        return value

    @field_validator("public_base_url")
    @classmethod
    def origin_only(cls, value: str) -> str:
        if urlsplit(value).path not in ("", "/"):
            raise ValueError("public_base_url_must_be_origin")
        return value.rstrip("/")
