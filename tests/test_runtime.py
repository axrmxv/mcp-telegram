import httpx
import pytest

from mcp_telegram import runtime as runtime_module
from mcp_telegram.lock import ProcessLock
from mcp_telegram.models import BridgeError
from mcp_telegram.runtime import Runtime


class TrackingTransport(httpx.AsyncBaseTransport):
    closed = False

    async def handle_async_request(self, request):
        raise AssertionError("no network expected")

    async def aclose(self):
        self.closed = True


async def test_runtime_cleans_up_on_lifespan_failure(settings):
    transport = TrackingTransport()
    runtime = Runtime(settings, transport)
    with pytest.raises(RuntimeError, match="test failure"):
        async with runtime.run():
            runtime.publisher.store.ping()
            raise RuntimeError("test failure")
    assert transport.closed
    with pytest.raises(BridgeError, match="service_not_ready"):
        _ = runtime.publisher
    assert await runtime.verify_token("anything") is None
    with ProcessLock(settings.database_path.with_suffix(".lock")):
        pass


async def test_runtime_closes_http_client_on_startup_failure(settings, monkeypatch):
    transport = TrackingTransport()

    def fail_startup(*args):
        raise RuntimeError("startup failure")

    monkeypatch.setattr(runtime_module, "make_publisher", fail_startup)
    with pytest.raises(RuntimeError, match="startup failure"):
        async with Runtime(settings, transport).run():
            pytest.fail("startup should fail")
    assert transport.closed
    with ProcessLock(settings.database_path.with_suffix(".lock")):
        pass
