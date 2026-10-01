from dataclasses import dataclass
from typing import Literal

import httpx


@dataclass
class SendFailure(Exception):
    code: str
    outcome: Literal["failed", "unknown"]
    retry_after: float | None = None


class Telegram:
    def __init__(self, client: httpx.AsyncClient, token: str, channel: str):
        self.client = client
        self.url = f"https://api.telegram.org/bot{token}/sendMessage"
        self.channel = channel

    async def send(self, text: str) -> int:
        try:
            response = await self.client.post(
                self.url,
                json={
                    "chat_id": self.channel,
                    "text": text,
                    "link_preview_options": {"is_disabled": True},
                },
            )
        except (httpx.ConnectError, httpx.ConnectTimeout, httpx.PoolTimeout):
            raise SendFailure("connection_not_established", "failed", 1) from None
        except httpx.HTTPError:
            raise SendFailure("transport_outcome_unknown", "unknown") from None
        # Even a 5xx can arrive after the upstream committed the message.
        if response.status_code >= 500:
            raise SendFailure("upstream_outcome_unknown", "unknown")
        try:
            body = response.json()
            if not isinstance(body, dict):
                raise ValueError
            if response.status_code == 200 and body.get("ok") is True:
                result = body["result"]
                mid = result["message_id"]
                if (
                    type(mid) is not int
                    or mid <= 0
                    or str(result["chat"]["id"]) != self.channel
                    or result["chat"]["type"] != "channel"
                ):
                    raise ValueError
                return mid
            if body.get("ok") is False and body.get("error_code") == response.status_code:
                if response.status_code == 429:
                    delay = body.get("parameters", {}).get("retry_after")
                    retry = float(delay) if type(delay) is int and 0 <= delay <= 10 else None
                    raise SendFailure("telegram_rate_limited", "failed", retry)
                if 400 <= response.status_code < 500:
                    raise SendFailure(f"telegram_rejected_{response.status_code}", "failed")
        except (ValueError, KeyError, TypeError, AttributeError):
            pass
        raise SendFailure("invalid_response_outcome_unknown", "unknown")
