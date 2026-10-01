from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from datetime import date
from urllib.parse import urlsplit

import httpx
import uvicorn
from mcp.server.auth.settings import AuthSettings
from mcp.server.fastmcp import FastMCP
from mcp.server.transport_security import TransportSecuritySettings
from mcp.types import CallToolResult, TextContent, ToolAnnotations
from pydantic import AnyHttpUrl, ValidationError
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse

from .config import Settings
from .middleware import RateLimit
from .models import BridgeError, Digest, Publication, PublicationId
from .runtime import Runtime, configure_logging, load_settings


def result(publication: Publication) -> CallToolResult:
    return CallToolResult(
        content=[TextContent(type="text", text=publication.model_dump_json())],
        structuredContent=publication.model_dump(mode="json"),
    )


def error_result(code: str) -> CallToolResult:
    return CallToolResult(isError=True, content=[TextContent(type="text", text=code)])


def create_app(
    settings: Settings, *, transport: httpx.AsyncBaseTransport | None = None
) -> Starlette:
    runtime = Runtime(settings, transport)

    @asynccontextmanager
    async def lifespan(app: Starlette) -> AsyncIterator[None]:
        async with runtime.run(), mcp.session_manager.run():
            yield

    mcp = FastMCP(
        "mcp-telegram",
        instructions="Publish supplied finished digests to one configured channel. "
        "Use real URLs. Never regenerate or guess links. "
        "Unknown delivery requires operator reconciliation.",
        stateless_http=True,
        json_response=True,
        log_level="CRITICAL",
        max_request_body_size=262_144,
        token_verifier=runtime,
        auth=AuthSettings(
            issuer_url=AnyHttpUrl(settings.oauth_issuer),
            resource_server_url=AnyHttpUrl(settings.resource_url),
            required_scopes=[settings.oauth_scope],
            validate_token_resource=True,
        ),
        transport_security=TransportSecuritySettings(
            enable_dns_rebinding_protection=True,
            allowed_hosts=[urlsplit(settings.public_base_url).netloc, "127.0.0.1:*", "localhost:*"],
            allowed_origins=[settings.public_base_url],
        ),
    )
    security = {"securitySchemes": [{"type": "oauth2", "scopes": [settings.oauth_scope]}]}

    @mcp.tool(
        annotations=ToolAnnotations(
            readOnlyHint=False, destructiveHint=True, idempotentHint=True, openWorldHint=True
        ),
        meta=security,
    )
    async def publish_digest(
        publication_id: PublicationId, publication_date: date, text: str
    ) -> CallToolResult:
        """Publish ready plain text and real URLs to the configured Telegram channel.

        This sends externally visible messages. Reuse the exact ID, date and text on retries.
        A changed payload conflicts. Never use a new ID to bypass an unknown or partial result.
        """
        try:
            digest = Digest(
                publication_id=publication_id, publication_date=publication_date, text=text
            )
            return result(await runtime.publisher.publish(digest))
        except ValidationError:
            return error_result(
                "invalid_digest: max 40000 characters; use plain text and real URLs"
            )
        except BridgeError as error:
            return error_result(str(error))
        except Exception:
            return error_result("internal_error_check_status_before_retry")

    @mcp.tool(
        annotations=ToolAnnotations(
            readOnlyHint=True, destructiveHint=False, idempotentHint=True, openWorldHint=False
        ),
        meta=security,
    )
    async def get_publication_status(publication_id: PublicationId) -> CallToolResult:
        """Read publication/part states, message IDs and safe errors. Never sends messages."""
        try:
            return result(runtime.publisher.store.status(publication_id))
        except BridgeError as error:
            return error_result(str(error))
        except Exception:
            return error_result("journal_unavailable")

    @mcp.custom_route("/healthz", methods=["GET"])  # type: ignore[untyped-decorator]
    async def health(request: Request) -> JSONResponse:
        try:
            runtime.publisher.store.ping()
            return JSONResponse({"status": "ok"})
        except Exception:
            return JSONResponse({"status": "unavailable"}, status_code=503)

    app = mcp.streamable_http_app()
    app.router.lifespan_context = lifespan
    app.add_middleware(RateLimit, limit=settings.calls_per_minute)
    return app


def main() -> None:
    configure_logging()
    uvicorn.run(
        create_app(load_settings()),
        host="0.0.0.0",
        port=8000,
        access_log=False,
        log_level="warning",
        proxy_headers=False,
    )


if __name__ == "__main__":
    main()
