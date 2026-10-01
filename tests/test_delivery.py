import asyncio
import json
from concurrent.futures import ThreadPoolExecutor
from datetime import date

import httpx
import pytest
from pydantic import ValidationError

from mcp_telegram.formatting import split_text, units
from mcp_telegram.models import BridgeError, Digest
from mcp_telegram.service import Publisher
from mcp_telegram.store import Store
from mcp_telegram.telegram import SendFailure, Telegram


def digest(text="Daily digest\nhttps://example.com/news?a=1&b=2", pid="daily:2026-10-01"):
    return Digest(publication_id=pid, publication_date=date(2026, 10, 1), text=text)


async def no_sleep(seconds):
    pass


def success(mid=42):
    return httpx.Response(
        200,
        json={
            "ok": True,
            "result": {"message_id": mid, "chat": {"id": -100123456, "type": "channel"}},
        },
    )


def publisher(store, handler):
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler))
    return Publisher(store, Telegram(client, "synthetic", "-100123456"), sleep=no_sleep), client


@pytest.mark.parametrize(
    "text",
    [
        "A & B <script> **literal**\nhttps://example.com/?a=1&b=2",
        ("😀" * 1500 + "\n\n") * 4,
        ("One paragraph.\n\n" * 1000),
        ("длинный текст " * 2000),
    ],
    ids=["literal", "emoji", "paragraphs", "cyrillic"],
)
def test_split_exact_and_within_limit(text):
    parts = split_text(text)
    assert "".join(parts) == text
    assert all(p.strip() and units(p) <= 4000 for p in parts)


def test_paragraph_boundary_and_intact_url():
    url = "https://example.com/" + "x" * 200
    text = "a" * 3900 + "\n\n" + url
    assert split_text(text) == ["a" * 3900 + "\n\n", url]


def test_oversized_unbroken_url_is_rejected():
    with pytest.raises(BridgeError, match="unsplittable"):
        split_text("https://example.com/" + "a" * 4000)


@pytest.mark.parametrize(
    "text",
    [" ", "\ue200cite\ue202turn1search0\ue201", "turn5view2", "abc\x00", "a" * 40001],
    ids=["empty", "citation", "reference", "control", "oversize"],
)
def test_bad_input(text):
    with pytest.raises(ValidationError):
        digest(text)


async def test_exact_retry_conflict_and_fixed_destination(store):
    requests = []

    def handler(request):
        requests.append(json.loads(request.content))
        return success()

    service, client = publisher(store, handler)
    async with client:
        first = await service.publish(digest())
        assert first.status == "published"
        assert await service.publish(digest()) == first
        with pytest.raises(BridgeError, match="conflict"):
            await service.publish(digest("changed"))
        changed_date = digest().model_copy(update={"publication_date": date(2026, 10, 2)})
        with pytest.raises(BridgeError, match="conflict"):
            await service.publish(changed_date)
    assert len(requests) == 1
    assert requests[0] == {
        "chat_id": "-100123456",
        "text": digest().text,
        "link_preview_options": {"is_disabled": True},
    }


async def test_concurrent_requests_have_one_send(store):
    started = asyncio.Event()
    release = asyncio.Event()
    calls = 0

    async def handler(request):
        nonlocal calls
        calls += 1
        started.set()
        await release.wait()
        return success()

    service, client = publisher(store, handler)
    async with client:
        original = asyncio.create_task(service.publish(digest()))
        await started.wait()
        repeats = await asyncio.gather(*(service.publish(digest()) for _ in range(20)))
        assert all(p.status == "publishing" for p in repeats)
        release.set()
        assert (await original).status == "published"
    assert calls == 1


async def test_disconnected_caller_does_not_cancel_send(store):
    started, release = asyncio.Event(), asyncio.Event()

    async def handler(request):
        started.set()
        await release.wait()
        return success()

    service, client = publisher(store, handler)
    async with client:
        caller = asyncio.create_task(service.publish(digest()))
        await started.wait()
        caller.cancel()
        with pytest.raises(asyncio.CancelledError):
            await caller
        pending_tasks = list(service.tasks)
        release.set()
        await asyncio.gather(*pending_tasks)
        assert store.status(digest().publication_id).status == "published"


@pytest.mark.parametrize(
    "failure",
    [
        httpx.ReadTimeout("secret in exception"),
        httpx.WriteTimeout("secret"),
        httpx.ReadError("secret"),
        httpx.Response(502),
        httpx.Response(200, text="not json"),
        httpx.Response(200, json={"ok": True, "result": {"message_id": 1}}),
    ],
)
async def test_uncertain_delivery_is_never_retried(store, failure):
    calls = 0

    def handler(request):
        nonlocal calls
        calls += 1
        if isinstance(failure, Exception):
            raise failure
        return failure

    service, client = publisher(store, handler)
    async with client:
        result = await service.publish(digest())
        assert result.status == "unknown"
        assert result.needs_reconciliation
        assert "secret" not in result.model_dump_json()
        assert await service.publish(digest()) == result
    assert calls == 1


@pytest.mark.parametrize(
    "failure",
    [
        httpx.ConnectError("secret"),
        httpx.ConnectTimeout("secret"),
        httpx.Response(
            429, json={"ok": False, "error_code": 429, "parameters": {"retry_after": 1}}
        ),
    ],
)
async def test_only_proven_safe_failures_retry_with_a_bound(store, failure):
    calls = 0

    def handler(request):
        nonlocal calls
        calls += 1
        if isinstance(failure, Exception):
            raise failure
        return failure

    service, client = publisher(store, handler)
    async with client:
        result = await service.publish(digest())
        assert result.status == "failed"
        assert result.parts[0].attempts == 3
    assert calls == 3


async def test_partial_resume_never_resends_sent_part(store):
    texts = []
    reject = True

    def handler(request):
        text = json.loads(request.content)["text"]
        texts.append(text)
        if reject and text.startswith("B"):
            return httpx.Response(403, json={"ok": False, "error_code": 403})
        return success(len(texts))

    service, client = publisher(store, handler)
    item = digest("A" * 3900 + "\n\n" + "B" * 300)
    async with client:
        assert (await service.publish(item)).status == "partial"
        assert (await service.publish(item)).status == "partial"
        reject = False
        store.prepare_resume(item.publication_id)
        await service.deliver(item.publication_id)
        assert store.status(item.publication_id).status == "published"
    assert len(texts) == 3
    assert texts[1] == texts[2]
    assert texts.count(texts[0]) == 1


def test_crash_recovery_and_operator_resolution(store):
    item = digest()
    assert store.create(item, split_text(item.text), 6)
    store.set_part(item.publication_id, 1, "sending")
    reopened = Store(store.path, "-100123456")
    reopened.recover()
    assert reopened.status(item.publication_id).status == "unknown"
    assert not reopened.create(item, split_text(item.text), 6)
    with pytest.raises(BridgeError, match="reconcile_unknown"):
        reopened.prepare_resume(item.publication_id)
    reopened.reconcile(item.publication_id, 1, 123)
    assert reopened.status(item.publication_id).status == "published"
    with pytest.raises(BridgeError):
        reopened.reconcile(item.publication_id, 1, None)


async def test_crash_after_success_before_journal_commit(store, monkeypatch):
    original = store.set_part

    def fail_commit(pid, number, state, **kwargs):
        if state == "sent":
            raise OSError("disk error with sensitive details")
        return original(pid, number, state, **kwargs)

    monkeypatch.setattr(store, "set_part", fail_commit)
    service, client = publisher(store, lambda request: success())
    async with client:
        assert (await service.publish(digest())).status == "unknown"


def test_channel_binding_and_persistent_rate_limit(store):
    store.create(digest(), split_text(digest().text), 1)
    assert not store.create(digest(), split_text(digest().text), 1)
    with pytest.raises(BridgeError, match="rate_limited"):
        store.create(digest(pid="different"), ["text"], 1)
    with pytest.raises(BridgeError, match="channel_mismatch"):
        Store(store.path, "-100999999")


def test_atomic_claim_across_independent_connections(store):
    item = digest()

    def claim(_):
        return store.create(item, split_text(item.text), 6)

    with ThreadPoolExecutor(max_workers=8) as pool:
        outcomes = list(pool.map(claim, range(16)))
    assert outcomes.count(True) == 1
    assert len(store.status(item.publication_id).parts) == 1


async def test_operator_confirmed_absence_can_resume(store):
    item = digest()
    store.create(item, [item.text], 6)
    store.set_part(item.publication_id, 1, "sending")
    store.recover()
    store.reconcile(item.publication_id, 1, None)
    service, client = publisher(store, lambda request: success())
    async with client:
        store.prepare_resume(item.publication_id)
        await service.deliver(item.publication_id)
    assert store.status(item.publication_id).status == "published"


async def test_shutdown_marks_inflight_unknown(store):
    started = asyncio.Event()

    async def handler(request):
        started.set()
        await asyncio.Event().wait()

    service, client = publisher(store, handler)
    async with client:
        caller = asyncio.create_task(service.publish(digest()))
        await started.wait()
        await service.close()
        with pytest.raises(asyncio.CancelledError):
            await caller
    assert store.status(digest().publication_id).status == "unknown"


async def test_unknown_cannot_retry_even_if_adapter_supplies_retry_hint(store):
    class UncertainSender:
        calls = 0

        async def send(self, text):
            self.calls += 1
            raise SendFailure("uncertain", "unknown", retry_after=1)

    sender = UncertainSender()
    service = Publisher(store, sender, sleep=no_sleep)
    assert (await service.publish(digest())).status == "unknown"
    assert sender.calls == 1


async def test_closed_publisher_does_not_accept_new_work(store):
    service, client = publisher(store, lambda request: pytest.fail("unexpected send"))
    async with client:
        await service.close()
        with pytest.raises(BridgeError, match="service_stopping"):
            await service.publish(digest())
    with pytest.raises(BridgeError, match="publication_not_found"):
        store.status(digest().publication_id)


@pytest.mark.parametrize("terminal", ["sent", "unknown"])
def test_terminal_part_cannot_reenter_sending(store, terminal):
    item = digest()
    store.create(item, [item.text], 6)
    store.set_part(item.publication_id, 1, "sending")
    store.set_part(item.publication_id, 1, terminal, message_id=42 if terminal == "sent" else None)
    with pytest.raises(BridgeError, match="invalid_part_transition"):
        store.set_part(item.publication_id, 1, "sending")
    assert store.status(item.publication_id).parts[0].state == terminal


def test_sent_part_requires_real_message_id(store):
    item = digest()
    store.create(item, [item.text], 6)
    store.set_part(item.publication_id, 1, "sending")
    with pytest.raises(BridgeError, match="invalid_sent_result"):
        store.set_part(item.publication_id, 1, "sent")
    assert store.status(item.publication_id).parts[0].state == "sending"
