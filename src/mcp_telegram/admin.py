"""Offline operator recovery. Deliberately not exposed as an MCP tool or HTTP route."""

import argparse
import asyncio

from .config import Settings
from .models import BridgeError
from .runtime import configure_logging, http_client, load_settings, make_publisher, open_store
from .store import Store


async def resume(store: Store, settings: Settings, pid: str) -> None:
    store.prepare_resume(pid)
    async with http_client() as client:
        publisher = make_publisher(store, settings, client)
        await publisher.deliver(pid)


def main() -> None:
    configure_logging()
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "action", choices=["status", "show-part", "mark-sent", "mark-absent", "resume"]
    )
    parser.add_argument("publication_id")
    parser.add_argument("--part", type=int)
    parser.add_argument("--message-id", type=int)
    parser.add_argument("--confirmed", action="store_true")
    args = parser.parse_args()
    if args.action in ("mark-sent", "mark-absent", "resume") and not args.confirmed:
        parser.error("reconcile in Telegram first; then supply --confirmed")
    if args.action in ("mark-sent", "mark-absent", "show-part") and (
        not args.part or args.part < 1
    ):
        parser.error("positive --part required")
    if args.action == "mark-sent" and (not args.message_id or args.message_id < 1):
        parser.error("positive --message-id required")
    try:
        settings = load_settings()
        with open_store(settings) as store:
            if args.action == "show-part":
                print(store.part_text(args.publication_id, args.part))
                return
            if args.action in ("mark-sent", "mark-absent"):
                store.reconcile(
                    args.publication_id,
                    args.part,
                    args.message_id if args.action == "mark-sent" else None,
                )
            elif args.action == "resume":
                asyncio.run(resume(store, settings, args.publication_id))
            print(store.status(args.publication_id).model_dump_json(indent=2))
    except (BridgeError, RuntimeError) as error:
        raise SystemExit(str(error)) from None
    except Exception:
        raise SystemExit("Recovery failed; inspect journal before retrying") from None


if __name__ == "__main__":
    main()
