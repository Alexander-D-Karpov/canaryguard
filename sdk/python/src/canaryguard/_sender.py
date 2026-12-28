"""Доставка событий и файлов в фоне.

Правило одно: телеметрия не роняет и не задерживает тест. Нет связи, события
копятся в памяти. Кончилось место, первыми пропадают логи, шаги остаются.
"""

from __future__ import annotations

import http.client
import json
import random
import sys
import threading
import time
from collections import deque
from collections.abc import Callable
from dataclasses import dataclass, field
from urllib.parse import quote, urlencode, urlsplit

BATCH_EVENTS = 100
BATCH_BYTES = 500_000
SEND_EVERY = 0.5
BUFFER_BYTES = 8 * 1024 * 1024
FILES_BYTES = 40 * 1024 * 1024
CALL_TIMEOUT = 5.0
UPLOAD_TIMEOUT = 30.0
MAX_PAUSE = 5.0


def warn(text: str) -> None:
    print(f"canaryguard: {text}", file=sys.stderr, flush=True)


class Refused(Exception):
    """Сервер понял запрос и отказал: повтор не поможет."""

    def __init__(self, status: int, body: str) -> None:
        super().__init__(f"HTTP {status}: {body}")
        self.status = status


class Busy(Exception):
    """Сейчас не вышло, но стоит повторить."""

    def __init__(self, detail: str, retry_after: float = 0) -> None:
        super().__init__(detail)
        self.retry_after = retry_after


class Connection:
    """Одно HTTP-соединение, которое само открывается заново после обрыва."""

    def __init__(self, url: str, token: str, timeout: float) -> None:
        parts = urlsplit(url)
        if parts.scheme not in ("http", "https") or not parts.hostname:
            raise ValueError(f"CANARY_TELEMETRY_URL is not an http address: {url!r}")
        self._secure = parts.scheme == "https"
        self._host = parts.hostname
        self._port = parts.port
        self._prefix = parts.path.rstrip("/")
        self._token = token
        self._timeout = timeout
        self._conn: http.client.HTTPConnection | None = None

    def request(self, method: str, path: str, body: bytes, headers: dict[str, str]) -> bytes:
        headers = {"Authorization": f"Bearer {self._token}", **headers}
        try:
            if self._conn is None:
                kind = http.client.HTTPSConnection if self._secure else http.client.HTTPConnection
                self._conn = kind(self._host, self._port, timeout=self._timeout)
            self._conn.request(method, self._prefix + path, body, headers)
            response = self._conn.getresponse()
            answer = response.read()
        except (OSError, http.client.HTTPException) as e:
            self.close()
            raise Busy(f"{type(e).__name__}: {e}") from e
        if response.status < 300:
            return answer
        text = answer[:300].decode("utf-8", "replace")
        if response.status in (408, 429) or response.status >= 500:
            self.close()
            raise Busy(f"HTTP {response.status}: {text}", _seconds(response.getheader("Retry-After")))
        raise Refused(response.status, text)

    def close(self) -> None:
        if self._conn is not None:
            self._conn.close()
            self._conn = None


def _seconds(value: str | None) -> float:
    try:
        return max(float(value or 0), 0)
    except ValueError:
        return 0


@dataclass
class _Item:
    body: bytes
    is_log: bool


@dataclass
class _File:
    name: str
    data: bytes
    key: str
    step: str
    milestone: str


@dataclass
class Sender:
    """Копит события и шлёт их из фонового потока. Файлы идут отдельным потоком,
    чтобы большой снимок экрана не задержал шаги."""

    url: str
    token: str
    buffer_bytes: int = BUFFER_BYTES
    lost: Callable[[int], dict[str, object]] | None = None  # событие о пропавших логах

    _lock: threading.Condition = field(default_factory=threading.Condition, init=False)
    _items: deque[_Item] = field(default_factory=deque, init=False)
    _files: deque[_File] = field(default_factory=deque, init=False)
    _size: int = field(default=0, init=False)
    _files_size: int = field(default=0, init=False)
    _lost_logs: int = field(default=0, init=False)
    _sending: int = field(default=0, init=False)
    _hurry: bool = field(default=False, init=False)
    _dead: str = field(default="", init=False)
    _threads: dict[str, threading.Thread] = field(default_factory=dict, init=False)

    def __post_init__(self) -> None:
        Connection(self.url, self.token, CALL_TIMEOUT)  # проверяет адрес сразу

    def put(self, event: dict[str, object], *, is_log: bool) -> None:
        body = json.dumps(event, ensure_ascii=False, separators=(",", ":")).encode("utf-8", "replace")
        with self._lock:
            if self._dead:
                return
            if self._size + len(body) > self.buffer_bytes:
                self._make_room(len(body))
            if self._size + len(body) > self.buffer_bytes:
                if is_log:
                    self._lost_logs += 1
                return
            self._items.append(_Item(body, is_log))
            self._size += len(body)
            self._start("events", self._send_events)
            # Первое событие будит спящий поток, полная пачка торопит собирающий.
            if len(self._items) == 1 or len(self._items) >= BATCH_EVENTS:
                self._lock.notify_all()

    def _make_room(self, need: int) -> None:
        # Освобождаем сразу восьмую часть, чтобы не перебирать очередь на каждой
        # строке.
        target = self.buffer_bytes - max(need, self.buffer_bytes // 8)
        kept: deque[_Item] = deque()
        for item in self._items:
            if item.is_log and self._size > target:
                self._size -= len(item.body)
                self._lost_logs += 1
            else:
                kept.append(item)
        self._items = kept

    def put_file(self, name: str, data: bytes, key: str, step: str, milestone: str) -> None:
        with self._lock:
            if self._dead:
                return
            if self._files_size + len(data) > FILES_BYTES:
                warn(f"{name} is dropped, too many files wait to be sent")
                return
            self._files.append(_File(name, data, key, step, milestone))
            self._files_size += len(data)
            self._start("files", self._send_files)
            self._lock.notify_all()

    def _start(self, name: str, target: Callable[[], None]) -> None:
        if name not in self._threads:
            thread = threading.Thread(target=target, name=f"canaryguard-{name}", daemon=True)
            self._threads[name] = thread
            thread.start()

    def flush(self, timeout: float) -> bool:
        """Ждёт, пока уйдёт всё накопленное. False, если не успело."""
        with self._lock:
            self._hurry = True
            self._lock.notify_all()
            return self._lock.wait_for(
                lambda: bool(self._dead) or not (self._items or self._files or self._sending or self._lost_logs),
                timeout,
            )

    def _send_events(self) -> None:
        connection = Connection(self.url, self.token, CALL_TIMEOUT)
        while not self._dead:
            batch = self._take()
            try:
                self._deliver(connection, [item.body for item in batch])
            finally:
                with self._lock:
                    self._sending -= 1
                    self._lock.notify_all()

    def _take(self) -> list[_Item]:
        with self._lock:
            self._lock.wait_for(lambda: self._items or self._lost_logs or self._dead)
            self._lock.wait_for(lambda: len(self._items) >= BATCH_EVENTS or self._hurry or self._dead, SEND_EVERY)
            batch: list[_Item] = []
            size = 0
            while (
                self._items
                and len(batch) < BATCH_EVENTS
                and (not batch or size + len(self._items[0].body) < BATCH_BYTES)
            ):
                item = self._items.popleft()
                batch.append(item)
                size += len(item.body)
            self._size -= size
            if self._lost_logs and self.lost:
                note = json.dumps(self.lost(self._lost_logs), ensure_ascii=False).encode()
                batch.append(_Item(note, True))
            self._lost_logs = 0
            self._sending += 1
            return batch

    def _deliver(self, connection: Connection, events: list[bytes]) -> None:
        if not events:
            return
        body = b'{"events":[' + b",".join(events) + b"]}"
        path = "/canaryguard.v1.TelemetryService/Ingest"
        try:
            answer = self._repeat(connection, "POST", path, body, {"Content-Type": "application/json"})
        except Refused as e:
            if e.status in (400, 413) and len(events) > 1:
                # Негодное событие одно, остальные из-за него пропасть не должны.
                half = len(events) // 2
                self._deliver(connection, events[:half])
                self._deliver(connection, events[half:])
            elif e.status in (400, 413):
                warn(f"an event is refused and dropped, {e}")
            else:
                self._stop(str(e))
            return
        if not answer:
            return
        try:
            rejected = json.loads(answer).get("rejected", [])
        except (ValueError, AttributeError):
            return
        for r in rejected:
            warn(f"an event is rejected: {r.get('reason', '')}")

    def _repeat(self, connection: Connection, method: str, path: str, body: bytes, headers: dict[str, str]) -> bytes:
        pause = 0.2
        while not self._dead:
            try:
                return connection.request(method, path, body, headers)
            except Busy as e:
                time.sleep(max(pause * random.uniform(0.5, 1), min(e.retry_after, MAX_PAUSE)))
                pause = min(pause * 2, MAX_PAUSE)
        return b""

    def _stop(self, reason: str) -> None:
        with self._lock:
            if not self._dead:
                warn(f"telemetry is off, {reason}")
            self._dead = reason
            self._items.clear()
            self._files.clear()
            self._size = self._files_size = self._lost_logs = 0
            self._lock.notify_all()

    def _send_files(self) -> None:
        connection = Connection(self.url, self.token, UPLOAD_TIMEOUT)
        while not self._dead:
            with self._lock:
                self._lock.wait_for(lambda: self._files or self._dead)
                if self._dead:
                    return
                file = self._files.popleft()
                self._sending += 1
            query = urlencode({"step": file.step, "milestone": file.milestone})
            try:
                headers = {"Idempotency-Key": file.key, "Content-Type": "application/octet-stream"}
                self._repeat(connection, "PUT", f"/files/{quote(file.name, safe='')}?{query}", file.data, headers)
            except Refused as e:
                warn(f"{file.name} is refused, {e}")
            finally:
                with self._lock:
                    self._files_size -= len(file.data)
                    self._sending -= 1
                    self._lock.notify_all()
