from __future__ import annotations

import json
import threading
from collections.abc import Callable, Iterator
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import pytest

from canaryguard import _report, _spans

Answer = tuple[int, dict[str, str], bytes]


class Platform:
    """Поддельный агент: помнит всё, что принял."""

    def __init__(self) -> None:
        self.batches: list[list[dict[str, Any]]] = []
        self.files: dict[str, tuple[str, bytes]] = {}
        self.tokens: set[str] = set()
        self.answers: list[Answer | None] = []  # None: оборвать связь после приёма
        self.refuse: Callable[[dict[str, Any]], bool] = lambda e: False
        platform = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args: object) -> None:
                pass

            def handle_any(self) -> None:
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                platform.tokens.add(self.headers.get("Authorization", ""))
                answer: Answer | None = platform.answers.pop(0) if platform.answers else (200, {}, b"{}")
                if answer is None or answer[0] == 200:
                    answer = platform.take(self, body) or answer
                if answer is None:
                    self.close_connection = True
                    self.connection.close()
                    return
                status, headers, reply = answer
                self.send_response(status)
                for k, v in headers.items():
                    self.send_header(k, v)
                self.send_header("Content-Length", str(len(reply)))
                self.end_headers()
                self.wfile.write(reply)

            do_POST = do_PUT = handle_any

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.server.server_port}"

    def take(self, request: BaseHTTPRequestHandler, body: bytes) -> Answer | None:
        if request.path.startswith("/files/"):
            self.files[request.headers["Idempotency-Key"]] = (request.path, body)
            return None
        events = json.loads(body)["events"]
        if any(self.refuse(e) for e in events):
            return 400, {}, b"bad event"
        self.batches.append(events)
        return None

    @property
    def events(self) -> list[dict[str, Any]]:
        """События без повторов."""
        seen: set[str] = set()
        out = []
        for e in (e for b in self.batches for e in b):
            if e["id"] not in seen:
                seen.add(e["id"])
                out.append(e)
        return out

    def short(self) -> list[str]:
        out = []
        for e in self.events:
            kind = next(k for k in e if k not in ("id", "time"))
            body = e[kind]
            place = "/".join(x for x in (body.get("milestone", ""), body.get("step", "")) if x) or body.get(
                "scenario", ""
            )
            text = body.get("error") or body.get("text", "").splitlines()[:1]
            out.append(" ".join(x for x in (kind, place, text if isinstance(text, str) else "".join(text)) if x))
        return out


@pytest.fixture
def platform() -> Iterator[Platform]:
    p = Platform()
    _spans._names.clear()
    remote = _report.Remote(p.url, "token")
    _report.use(remote)
    yield p
    _report.use(None)
    remote._sender._stop("test is over")
    p.server.shutdown()
    p.server.server_close()
