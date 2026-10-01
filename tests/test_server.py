import json
import time
from contextlib import asynccontextmanager

import httpx
import jwt
import pytest
from cryptography.hazmat.primitives.asymmetric import rsa

from mcp_telegram.auth import OAuthVerifier
from mcp_telegram.lock import ProcessLock
from mcp_telegram.server import create_app


@pytest.fixture
def key():
    return rsa.generate_private_key(public_exponent=65537, key_size=2048)


def claims(settings):
    return {
        "iss": settings.oauth_issuer,
        "aud": settings.public_base_url + "/mcp",
        "sub": "owner",
        "iat": int(time.time()),
        "exp": int(time.time()) + 300,
        "scope": "digest:publish",
    }


async def test_oauth_verification(settings, key):
    public = json.loads(jwt.algorithms.RSAAlgorithm.to_jwk(key.public_key()))
    public["kid"] = "test"
    async with httpx.AsyncClient(
        transport=httpx.MockTransport(lambda request: httpx.Response(200, json={"keys": [public]}))
    ) as client:
        verifier = OAuthVerifier(settings, client)
        valid = jwt.encode(claims(settings), key, algorithm="RS256", headers={"kid": "test"})
        assert await verifier.verify_token(valid) is not None
        for override in (
            {"aud": "elsewhere"},
            {"iss": "someone_else"},
            {"sub": "intruder"},
            {"exp": 1},
            {"scope": "read"},
        ):
            token = jwt.encode(
                claims(settings) | override, key, algorithm="RS256", headers={"kid": "test"}
            )
            assert await verifier.verify_token(token) is None
        assert await verifier.verify_token("arbitrary-api-key") is None
        assert (
            await verifier.verify_token(jwt.encode(claims(settings), "x" * 32, algorithm="HS256"))
            is None
        )


def test_process_lock_prevents_second_owner(tmp_path):
    with ProcessLock(tmp_path / "db.lock"):
        with pytest.raises(RuntimeError, match="database_in_use"):
            with ProcessLock(tmp_path / "db.lock"):
                pass
    with ProcessLock(tmp_path / "db.lock"):
        pass


@asynccontextmanager
async def app_client(settings, transport=None):
    app = create_app(settings, transport=transport)
    async with (
        app.router.lifespan_context(app),
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app), base_url="https://bridge.example.com"
        ) as client,
    ):
        yield client


async def rpc(client, method, params=None, token="test", identifier=1):
    return await client.post(
        "/mcp",
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/json, text/event-stream",
        },
        json={"jsonrpc": "2.0", "id": identifier, "method": method, "params": params or {}},
    )


async def test_streamable_http_auth_discovery_tools_and_send(settings, key):
    public = json.loads(jwt.algorithms.RSAAlgorithm.to_jwk(key.public_key()))
    public["kid"] = "test"
    sent = []

    async def mock_send(request):
        if str(request.url) == settings.oauth_jwks_url:
            return httpx.Response(200, json={"keys": [public]}, request=request)
        if request.url.host == "api.telegram.org":
            sent.append(json.loads(request.content))
            return httpx.Response(
                200,
                json={
                    "ok": True,
                    "result": {"message_id": 17, "chat": {"id": -100123456, "type": "channel"}},
                },
                request=request,
            )
        raise AssertionError("unexpected outbound request")

    token = jwt.encode(claims(settings), key, algorithm="RS256", headers={"kid": "test"})
    async with app_client(settings, httpx.MockTransport(mock_send)) as client:
        assert (await client.get("/healthz")).json() == {"status": "ok"}
        rejected = await rpc(client, "tools/list", token="bad")
        assert rejected.status_code == 401
        assert "resource_metadata=" in rejected.headers["www-authenticate"]
        metadata = await client.get("/.well-known/oauth-protected-resource/mcp")
        assert metadata.status_code == 200
        assert metadata.json()["resource"] == settings.public_base_url + "/mcp"
        init = await rpc(
            client,
            "initialize",
            {
                "protocolVersion": "2025-03-26",
                "capabilities": {},
                "clientInfo": {"name": "local-test", "version": "1"},
            },
            token,
        )
        assert init.status_code == 200
        assert "serverInfo" in init.json()["result"]
        tools = (await rpc(client, "tools/list", token=token)).json()["result"]["tools"]
        assert {t["name"] for t in tools} == {"publish_digest", "get_publication_status"}
        publish = next(t for t in tools if t["name"] == "publish_digest")
        assert publish["annotations"]["readOnlyHint"] is False
        assert publish["annotations"]["idempotentHint"] is True
        assert "channel" not in publish["inputSchema"]["properties"]
        args = {
            "publication_id": "test:2026-10-01",
            "publication_date": "2026-10-01",
            "text": "Ready text\nhttps://example.com",
        }
        for _ in range(2):
            reply = await rpc(
                client, "tools/call", {"name": "publish_digest", "arguments": args}, token
            )
            assert reply.json()["result"]["structuredContent"]["status"] == "published"
        assert len(sent) == 1
        status = await rpc(
            client,
            "tools/call",
            {
                "name": "get_publication_status",
                "arguments": {"publication_id": args["publication_id"]},
            },
            token,
        )
        assert status.json()["result"]["structuredContent"]["parts"][0]["message_id"] == 17
        oversized = await client.post(
            "/mcp",
            content="x" * 262145,
            headers={
                "Authorization": f"Bearer {token}",
                "Accept": "application/json, text/event-stream",
            },
        )
        assert oversized.status_code == 413


async def test_request_rate_limit(settings):
    settings.calls_per_minute = 1
    async with app_client(settings) as client:
        assert (await rpc(client, "tools/list")).status_code == 401
        assert (await rpc(client, "tools/list")).status_code == 429


async def test_application_is_unavailable_without_lifespan(settings):
    app = create_app(settings)
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url=settings.public_base_url
    ) as client:
        assert (await client.get("/healthz")).status_code == 503
        assert (await rpc(client, "tools/list")).status_code == 401
    assert not settings.database_path.exists()
