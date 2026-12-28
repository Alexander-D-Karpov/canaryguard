"""Куда сообщать: на платформу или в консоль."""

from __future__ import annotations

import atexit
import os
import secrets
import sys
import threading
import time
from datetime import UTC, datetime
from typing import Literal, Protocol

from canaryguard._sender import Sender, warn

Level = Literal["DEBUG", "INFO", "WARN", "ERROR"]
Place = tuple[str, str]  # этап и шаг

MAX_TEXT = 16 * 1024
EXIT_LIMIT = 9.0  # агент даёт контейнеру 10 секунд на выход


class Reporter(Protocol):
    def start(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str) -> None: ...
    def finish(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str, ms: int) -> None: ...
    def fail(self, name: str, milestone: str, ms: int, error: str) -> None: ...
    def log(self, level: Level, text: str, place: Place) -> None: ...
    def heartbeat(self) -> None: ...
    def attach(self, name: str, data: bytes, place: Place) -> None: ...
    def close(self, timeout: float) -> None: ...


def cut(text: str) -> str:
    raw = text.encode("utf-8", "replace")
    if len(raw) <= MAX_TEXT:
        return text
    return raw[:MAX_TEXT].decode("utf-8", "ignore") + "... truncated"


class Remote:
    """Шлёт события агенту."""

    def __init__(self, url: str, token: str) -> None:
        self._prefix = secrets.token_hex(4)
        self._lock = threading.Lock()
        self._number = 0
        self._last = 0.0
        self._sender = Sender(url, token, lost=self._lost)

    def _event(self, kind: str, body: dict[str, object]) -> dict[str, object]:
        self._number += 1
        self._last = time.monotonic()
        now = datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%S.%fZ")
        return {"id": f"{self._prefix}-{self._number}", "time": now, kind: {k: v for k, v in body.items() if v}}

    def _put(self, kind: str, is_log: bool = False, /, **body: object) -> None:
        # Номер и место в очереди выдаются вместе, иначе потоки перепутали бы
        # порядок.
        with self._lock:
            self._sender.put(self._event(kind, body), is_log=is_log)

    def _lost(self, count: int) -> dict[str, object]:
        text = f"{count} log lines were dropped, telemetry could not keep up"
        return {
            "id": f"{self._prefix}-lost-{secrets.token_hex(4)}",
            "log_chunk": {"text": text, "level": "LOG_LEVEL_WARN"},
        }

    def start(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str) -> None:
        if kind == "step":
            self._put("step_start", step=name, milestone=milestone)
        elif kind == "milestone":
            self._put("milestone_start", milestone=name)
        else:
            self._put("scenario_start", scenario=name)

    def finish(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str, ms: int) -> None:
        if kind == "step":
            self._put("step_pass", step=name, milestone=milestone, duration_ms=ms)
        elif kind == "milestone":
            self._put("milestone_complete", milestone=name)
        else:
            self._put("scenario_complete", scenario=name)

    def fail(self, name: str, milestone: str, ms: int, error: str) -> None:
        self._put("step_fail", step=name, milestone=milestone, duration_ms=ms, error=cut(error))

    def log(self, level: Level, text: str, place: Place) -> None:
        self._put("log_chunk", True, text=cut(text), level=f"LOG_LEVEL_{level}", milestone=place[0], step=place[1])

    def heartbeat(self) -> None:
        if time.monotonic() - self._last > 1:
            self._put("heartbeat")

    def attach(self, name: str, data: bytes, place: Place) -> None:
        with self._lock:
            self._number += 1
            key = f"{self._prefix}-{self._number}"
            self._last = time.monotonic()
        self._sender.put_file(name, data, key, step=place[1], milestone=place[0])

    def close(self, timeout: float) -> None:
        if not self._sender.flush(timeout):
            warn("not all events were sent before exit")


class Console:
    """Печатает деревом, когда платформы рядом нет."""

    def __init__(self) -> None:
        self._color = sys.stdout.isatty()

    def _print(self, depth: int, text: str, color: str = "") -> None:
        if color and self._color:
            text = f"\x1b[{color}m{text}\x1b[0m"
        print("  " * depth + text, flush=True)

    @staticmethod
    def _depth(place: Place) -> int:
        return 1 + bool(place[0]) + bool(place[1])

    def start(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str) -> None:
        self._print({"scenario": 0, "milestone": 1, "step": 1 + bool(milestone)}[kind], name, "1")

    def finish(self, kind: Literal["scenario", "milestone", "step"], name: str, milestone: str, ms: int) -> None:
        if kind == "step":
            self._print(self._depth((milestone, name)), f"ok, {ms} ms", "32")
        elif kind == "scenario":
            self._print(0, f"passed in {ms} ms", "32")

    def fail(self, name: str, milestone: str, ms: int, error: str) -> None:
        self._print(self._depth((milestone, name)), f"failed, {ms} ms: {error}", "31")

    def log(self, level: Level, text: str, place: Place) -> None:
        for line in text.splitlines() or [""]:
            self._print(self._depth(place), line, {"DEBUG": "90", "WARN": "33", "ERROR": "31"}.get(level, ""))

    def heartbeat(self) -> None:
        pass

    def attach(self, name: str, data: bytes, place: Place) -> None:
        self._print(self._depth(place), f"file {name}, {len(data)} bytes")

    def close(self, timeout: float) -> None:
        pass


_current: Reporter | None = None
_guard = threading.Lock()
_closed = False


def reporter() -> Reporter:
    """Выбирает получателя при первом обращении."""
    global _current
    if _current is None:
        with _guard:
            if _current is None:
                _current = _choose(os.environ.get("CANARY_TELEMETRY_URL", ""), os.environ.get("CANARY_TOKEN", ""))
                atexit.register(close)
    return _current


def _choose(url: str, token: str) -> Reporter:
    if not (url and token):
        return Console()
    try:
        return Remote(url, token)
    except ValueError as e:
        warn(str(e))
        return Console()


def close() -> None:
    """Досылает накопленное. Работает один раз: на выход есть только 10 секунд."""
    global _closed
    if _current is not None and not _closed:
        _closed = True
        _current.close(EXIT_LIMIT)


def use(new: Reporter | None) -> None:
    """Подменяет получателя. Нужно только тестам самого SDK."""
    global _current, _closed
    _current, _closed = new, False
