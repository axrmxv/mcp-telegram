import re
from datetime import date
from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator

PublicationId = Annotated[
    str, Field(min_length=1, max_length=100, pattern=r"^[A-Za-z0-9][A-Za-z0-9_.:-]*$")
]
PartState = Literal["pending", "sending", "sent", "failed", "unknown"]
PublicationState = Literal["publishing", "published", "failed", "partial", "unknown"]


class Digest(BaseModel):
    model_config = ConfigDict(extra="forbid", hide_input_in_errors=True)
    publication_id: PublicationId
    publication_date: date
    text: str = Field(min_length=1, max_length=40_000)

    @field_validator("text")
    @classmethod
    def check_text(cls, text: str) -> str:
        if not text.strip():
            raise ValueError("empty_text")
        if re.search(
            r"[\ue200\ue201\ue202]|turn\d+(?:search|view|file)\d+|contentReference\[", text
        ):
            raise ValueError("citation_markers_use_real_urls")
        if any((ord(c) < 32 and c not in "\r\n\t") or 0xD800 <= ord(c) <= 0xDFFF for c in text):
            raise ValueError("invalid_text_characters")
        return text


class Part(BaseModel):
    number: int
    state: PartState
    message_id: int | None = None
    attempts: int
    error: str | None = None


class Publication(BaseModel):
    publication_id: str
    publication_date: str
    status: PublicationState
    content_sha256: str
    parts: list[Part]
    needs_reconciliation: bool


def publication_state(*, active: bool, parts: list[Part]) -> PublicationState:
    states = {part.state for part in parts}
    if "unknown" in states:
        return "unknown"
    if active:
        return "publishing"
    if states == {"sent"}:
        return "published"
    if "sent" in states:
        return "partial"
    return "failed"


class BridgeError(Exception):
    """Only fixed public error codes; never attach requests or secrets."""
