import re

from .models import BridgeError


def units(text: str) -> int:
    """Conservative UTF-16 count also keeps supplementary characters within Telegram limits."""
    return len(text.encode("utf-16-le")) // 2


def split_text(text: str, limit: int = 4000) -> list[str]:
    """Exact substrings, preferring paragraphs, then lines, then whitespace. Never split a URL."""
    parts: list[str] = []
    while units(text) > limit:
        size = 0
        end = 0
        for c in text:
            size += 2 if ord(c) > 0xFFFF else 1
            if size > limit:
                break
            end += 1
        cut = 0
        for pattern in (r"\r?\n\r?\n", r"\r?\n", r"\s+"):
            candidates = [
                m.end() for m in re.finditer(pattern, text[:end]) if text[: m.end()].strip()
            ]
            if candidates:
                cut = candidates[-1]
                break
        if not cut:
            raise BridgeError("unsplittable_block_or_url")
        parts.append(text[:cut])
        text = text[cut:]
    if text:
        if not text.strip():
            raise BridgeError("oversized_trailing_whitespace")
        parts.append(text)
    if len(parts) > 20:
        raise BridgeError("too_many_parts")
    return parts
