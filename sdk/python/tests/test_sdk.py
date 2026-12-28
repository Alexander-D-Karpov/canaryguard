from __future__ import annotations

import asyncio
import logging
import os
import signal
import subprocess
import sys
import textwrap
import threading
import time
from pathlib import Path
from typing import Any

import pytest
import yaml
from conftest import Platform
from jsonschema import Draft202012Validator

from canaryguard import LogHandler, _report, _spans, attach, heartbeat, log, milestone, scenario, step

ROOT = Path(__file__).parents[3]


def test_whole_story(platform: Platform) -> None:
    @step("Log in")
    def log_in(user: str) -> str:
        log.info("user %s", user)
        return "ok"

    @milestone("Account")
    def account() -> None:
        assert log_in("demo") == "ok"
        with step("Open profile"):
            pass

    @scenario("Checkout")
    def checkout() -> int:
        account()
        return 7

    assert checkout() == 7
    _report.close()
    assert platform.short() == [
        "scenario_start Checkout",
        "milestone_start Account",
        "step_start Account/Log in",
        "log_chunk Account/Log in user demo",
        "step_pass Account/Log in",
        "step_start Account/Open profile",
        "step_pass Account/Open profile",
        "milestone_complete Account",
        "scenario_complete Checkout",
    ]
    assert platform.tokens == {"Bearer token"}
    numbers = [int(e["id"].split("-")[1]) for e in platform.events]
    assert numbers == list(range(1, 10))


def test_failure_goes_through_every_level(platform: Platform) -> None:
    with pytest.raises(AssertionError), scenario("Checkout"), milestone("Payment"), step("Pay"), step("Ask the bank"):
        code = 502
        assert code == 200, f"expected 200, got {code}"
    _report.close()
    story = platform.short()
    assert story[-3] == "log_chunk Payment/Ask the bank Traceback (most recent call last):"
    assert story[-2:] == [
        "step_fail Payment/Ask the bank expected 200, got 502",
        "step_fail Payment/Pay expected 200, got 502",
    ]
    assert sum("Traceback" in s for s in story) == 1
    stack = next(e["log_chunk"]["text"] for e in platform.events if "log_chunk" in e)
    assert "_spans.py" not in stack and "expected 200" in stack


def test_error_text() -> None:
    def text(error: type[BaseException], *args: object) -> str:
        try:
            raise error(*args)
        except BaseException as e:
            return _spans.describe(e)

    assert text(ValueError, "bad") == "ValueError: bad"
    assert text(KeyError) == "KeyError"


def test_same_step_twice(platform: Platform) -> None:
    @step("Pay")
    def pay(ok: bool) -> None:
        assert ok, "declined"

    with milestone("Payment"):
        with pytest.raises(AssertionError):
            pay(False)
        pay(True)
    with milestone("Refund"):
        pay(True)
    _report.close()
    names = [s for s in platform.short() if s.startswith("step_start")]
    assert names == ["step_start Payment/Pay", "step_start Payment/Pay #2", "step_start Refund/Pay"]


def test_async_and_threads(platform: Platform) -> None:
    @step("Wait")
    async def wait(n: int) -> int:
        log.info("before %d", n)
        await asyncio.sleep(0.01 * (3 - n))
        log.info("after %d", n)
        return n

    async def one(n: int) -> int:
        with milestone(f"Task {n}"):
            return await wait(n)

    async def all_of_them() -> list[int]:
        return await asyncio.gather(*(one(n) for n in range(3)))

    assert asyncio.run(all_of_them()) == [0, 1, 2]

    def work(n: int) -> None:
        with milestone(f"Thread {n}"), step("Work"):
            for _ in range(50):
                log.info("thread %d", n)

    threads = [threading.Thread(target=work, args=(n,)) for n in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    _report.close()
    for e in platform.events:
        if chunk := e.get("log_chunk"):
            number = chunk["text"].split()[-1]
            assert chunk["milestone"] in (f"Task {number}", f"Thread {number}"), chunk
            assert chunk["step"] in ("Wait", "Work")
    numbers = [int(e["id"].split("-")[1]) for e in platform.events]
    assert numbers == sorted(numbers), "events are out of order"


def test_batches(platform: Platform) -> None:
    for i in range(1000):
        log.info("line %d", i)
    _report.close()
    assert [e["log_chunk"]["text"] for e in platform.events] == [f"line {i}" for i in range(1000)]
    assert max(len(b) for b in platform.batches) <= 100
    assert len(platform.batches) < 30


def test_events_leave_while_the_test_goes_on(platform: Platform) -> None:
    for i in range(1, 4):
        began = time.monotonic()
        log.info("hello")
        while len(platform.events) < i and time.monotonic() < began + 3:
            time.sleep(0.01)
        assert len(platform.events) == i
        assert time.monotonic() - began < 1.5
        time.sleep(0.2)


def test_retries(platform: Platform) -> None:
    platform.answers = [(503, {}, b""), (429, {"Retry-After": "0"}, b""), None, (200, {}, b"{}")]
    for i in range(150):
        log.info("line %d", i)
    _report.close()
    assert [e["log_chunk"]["text"] for e in platform.events] == [f"line {i}" for i in range(150)]


def test_bad_event_does_not_hold_others(platform: Platform) -> None:
    platform.refuse = lambda e: "poison" in e.get("log_chunk", {}).get("text", "")
    for i in range(90):
        log.info("poison" if i == 41 else f"line {i}")
    _report.close()
    assert len(platform.events) == 89


def test_wrong_token_stops_quietly(platform: Platform, capsys: pytest.CaptureFixture[str]) -> None:
    platform.answers = [(401, {}, b"token is not valid")]
    log.info("one")
    _report.close()
    began = time.monotonic()
    for _ in range(1000):
        log.info("more")
    assert time.monotonic() - began < 0.5
    assert capsys.readouterr().err.count("telemetry is off") == 1


def test_steps_survive_overflow() -> None:
    remote = _report.Remote("http://127.0.0.1:1", "token")
    remote._sender.buffer_bytes = 100_000
    _report.use(remote)
    try:
        for i in range(300):
            with step(f"Step {i}"):
                for _ in range(20):
                    log.info("x" * 100)
        kept = [i.body for i in remote._sender._items if not i.is_log]
        assert sum(b"step_pass" in b for b in kept) >= 250
        assert remote._sender._size <= 100_000
        assert remote._sender._lost_logs > 1000
    finally:
        _report.use(None)
        remote._sender._stop("test is over")


def test_lost_logs_are_mentioned(platform: Platform) -> None:
    remote = _report.reporter()
    assert isinstance(remote, _report.Remote)
    remote._sender.buffer_bytes = 20_000
    platform.answers = [(503, {}, b"")]
    for _ in range(2000):
        log.info("x" * 100)
    _report.close()
    assert any("log lines were dropped" in s for s in platform.short())


def test_files(platform: Platform, tmp_path: Path) -> None:
    shot = tmp_path / "снимок 1.png"
    shot.write_bytes(b"png")
    platform.answers = [(503, {}, b"")]
    with milestone("Payment"), step("Pay"):
        attach(shot)
        attach("reply.json", '{"a": 1}')
        attach(tmp_path / "missing.txt")
    _report.close()
    assert sorted(body for _, body in platform.files.values()) == [b"png", b'{"a": 1}']
    paths = [path for path, _ in platform.files.values()]
    assert all(p.endswith("?step=Pay&milestone=Payment") for p in paths)
    assert any(p.startswith("/files/%D1%81%D0%BD") for p in paths)


def test_heartbeat_is_rare(platform: Platform) -> None:
    log.info("start")
    remote = _report.reporter()
    assert isinstance(remote, _report.Remote)
    for _ in range(100):
        heartbeat()
    remote._last -= 2
    for _ in range(100):
        heartbeat()
    _report.close()
    assert platform.short() == ["log_chunk start", "heartbeat"]


def test_logging_handler_and_bad_format(platform: Platform) -> None:
    logger = logging.getLogger("shop")
    logger.addHandler(handler := LogHandler())
    logger.warning("slow %s", "answer")
    logger.removeHandler(handler)
    log.info("100% sure")
    log.info("%d items", "many")
    _report.close()
    assert platform.short() == ["log_chunk slow answer", "log_chunk 100% sure", "log_chunk %d items ('many',)"]
    assert platform.events[0]["log_chunk"]["level"] == "LOG_LEVEL_WARN"


def test_events_match_the_schema(platform: Platform) -> None:
    with scenario("S"), milestone("M"), step("A"):
        log.debug("текст \x00 \ud800")
        log.info("я" * 20_000)
        time.sleep(0.002)
    with pytest.raises(ValueError, match="x"), step("B"):
        raise ValueError("x")
    _report.close()
    spec = yaml.safe_load((ROOT / "api/gen/openapi/canaryguard.yaml").read_text())
    schemas = spec["components"]["schemas"]
    validator = Draft202012Validator(
        {"$ref": "#/components/schemas/canaryguard.v1.IngestRequest", "components": {"schemas": schemas}}
    )
    for batch in platform.batches:
        errors = list(validator.iter_errors({"events": batch}))
        assert not errors, errors[0]
    assert max(len(e.get("log_chunk", {}).get("text", "").encode()) for e in platform.events) < 17_000


def script(body: str, **env: str) -> subprocess.Popen[str]:
    code = "from canaryguard import *\nimport time, sys\n" + textwrap.dedent(body)
    base = {"PATH": os.environ["PATH"], "PYTHONPATH": str(Path(__file__).parents[1] / "src"), "PYTHONUNBUFFERED": "1"}
    return subprocess.Popen(
        [sys.executable, "-c", code], env={**base, **env}, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True
    )


@pytest.mark.parametrize(
    ("body", "code"),
    [
        ("@scenario('S')\ndef s():\n  with step('A'): pass\ns.run()", 0),
        ("@scenario('S')\ndef s():\n  with step('A'): assert 1 == 2\ns.run()", 1),
        ("@scenario('S')\ndef s():\n  with milestone('M'): 1/0\ns.run()", 1),
        ("@scenario('S')\ndef s(): raise RuntimeError('x')\ns.run()", 1),
        ("@scenario('S')\ndef s(): sys.exit(5)\ns.run()", 5),
        ("@scenario('S')\nasync def s():\n  with step('A'): raise ValueError()\ns.run()", 1),
        ("with scenario('S'), step('A'): 1/0", 1),
    ],
)
def test_exit_code(platform: Platform, body: str, code: int) -> None:
    p = script(body, CANARY_TELEMETRY_URL=platform.url, CANARY_TOKEN="t")
    p.communicate(timeout=20)
    assert p.returncode == code
    assert platform.short()[0] == "scenario_start S"
    assert ("scenario_complete S" in platform.short()) == (code == 0)


def test_sigterm(platform: Platform) -> None:
    p = script(
        """
        @scenario("S")
        def s():
            with step("Slow"):
                try: time.sleep(60)
                finally: log.info("cleaned up")
        s.run()
        """,
        CANARY_TELEMETRY_URL=platform.url,
        CANARY_TOKEN="t",
    )
    deadline = time.monotonic() + 10
    while len(platform.events) < 2 and time.monotonic() < deadline:
        time.sleep(0.01)
    p.send_signal(signal.SIGTERM)
    p.communicate(timeout=10)
    assert p.returncode == 143
    assert platform.short() == ["scenario_start S", "step_start Slow", "log_chunk Slow cleaned up"]


def test_exit_without_server_is_bounded() -> None:
    began = time.monotonic()
    p = script(
        "@scenario('S')\ndef s():\n  with step('A'): pass\ns.run()",
        CANARY_TELEMETRY_URL="http://127.0.0.1:1",
        CANARY_TOKEN="t",
    )
    _, err = p.communicate(timeout=20)
    assert p.returncode == 0, "telemetry must not fail the test"
    assert 8 < time.monotonic() - began < 11
    assert "not all events were sent" in err


def test_assert_without_a_message_shows_the_line(tmp_path: Path) -> None:
    program = tmp_path / "canary.py"
    program.write_text("from canaryguard import step\nvalue = 3\nwith step('A'):\n    assert value == 4\n")
    env = {**os.environ, "PYTHONPATH": str(Path(__file__).parents[1] / "src")}
    done = subprocess.run([sys.executable, str(program)], env=env, capture_output=True, text=True, check=False)
    assert "ms: assert value == 4" in done.stdout


def test_console() -> None:
    p = script(
        """
        with scenario("Checkout"):
            with milestone("Cart"):
                with step("Add to cart"):
                    log.info("POST /api/cart 201")
                    attach("reply.json", "{}")
            with step("Pay"):
                assert False, "declined"
        """
    )
    out, _ = p.communicate(timeout=10)
    lines = [line for line in out.splitlines() if "File" not in line and "assert" not in line]
    assert lines[:6] == [
        "Checkout",
        "  Cart",
        "    Add to cart",
        "      POST /api/cart 201",
        "      file reply.json, 2 bytes",
        "      ok, 0 ms",
    ]
    assert any(line.startswith("    failed, ") and line.endswith(": declined") for line in lines)


def test_api_is_typed(tmp_path: Path) -> None:
    program = tmp_path / "typed.py"
    program.write_text(
        textwrap.dedent(
            """
            from typing import assert_type
            from canaryguard import scenario, step

            @step("A")
            def a(x: int) -> str: return str(x)

            @scenario("S")
            def s(n: int) -> str: return a(n)

            assert_type(a(1), str)
            assert_type(s(1), str)
            s.run(1)
            """
        )
    )
    done: subprocess.CompletedProcess[Any] = subprocess.run(
        [sys.executable, "-m", "mypy", "--strict", str(program)],
        env={**os.environ, "MYPYPATH": str(Path(__file__).parents[1] / "src")},
        capture_output=True,
        text=True,
        check=False,
    )
    assert done.returncode == 0, done.stdout
