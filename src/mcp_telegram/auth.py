import asyncio
import time
from typing import Any

import httpx
import jwt
from mcp.server.auth.provider import AccessToken

from .config import Settings


class OAuthVerifier:
    """Resource server only; an established external IdP owns login, PKCE and refresh tokens."""

    def __init__(self, settings: Settings, client: httpx.AsyncClient):
        self.settings = settings
        self.client = client
        self.keys: list[dict[str, Any]] = []
        self.fetched = float("-inf")
        self.lock = asyncio.Lock()

    async def verify_token(self, token: str) -> AccessToken | None:
        if len(token) > 8192:
            return None
        try:
            header = jwt.get_unverified_header(token)
            if header.get("alg") != "RS256" or not isinstance(header.get("kid"), str):
                return None
            async with self.lock:
                age = time.monotonic() - self.fetched
                known = any(k.get("kid") == header["kid"] for k in self.keys)
                if age > 300 or (not known and age > 30):
                    self.fetched = time.monotonic()
                    self.keys = []  # Fail closed on failed refresh, don't keep stale keys.
                    response = await self.client.get(self.settings.oauth_jwks_url)
                    response.raise_for_status()
                    self.keys = response.json()["keys"]
                key = next(k for k in self.keys if k.get("kid") == header["kid"])
            claims = jwt.decode(
                token,
                jwt.PyJWK.from_dict(key).key,
                algorithms=["RS256"],
                issuer=self.settings.oauth_issuer,
                audience=self.settings.resource_url,
                options={"require": ["exp", "iat", "iss", "aud", "sub"]},
            )
            if claims["sub"] != self.settings.oauth_allowed_subject:
                return None
            scopes = claims.get("scope", "").split()
            if self.settings.oauth_scope not in scopes:
                return None
            return AccessToken(
                token=token,
                client_id=str(claims.get("client_id", claims["sub"])),
                subject=claims["sub"],
                scopes=scopes,
                expires_at=int(claims["exp"]),
                resource=self.settings.resource_url,
            )
        except (
            jwt.PyJWTError,
            httpx.HTTPError,
            ValueError,
            TypeError,
            KeyError,
            AttributeError,
            StopIteration,
        ):
            return None
