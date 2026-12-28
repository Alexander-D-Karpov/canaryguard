"""Каждая поломка магазина роняет именно тот шаг, который должна."""

from __future__ import annotations

import json
import os
import subprocess
import sys
import threading
import urllib.error
import urllib.request
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

SDK = Path(__file__).parents[1]
sys.path.insert(0, str(SDK / "shop"))

import shop as shop_module  # noqa: E402


@pytest.fixture
def shop() -> Iterator[str]:
    server = shop_module.serve(0, "secret")
    threading.Thread(target=server.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{server.server_port}"
    server.shutdown()
    server.server_close()


def send(url: str, path: str, body: object = None) -> tuple[int, Any]:
    data = None if body is None else json.dumps(body).encode()
    try:
        with urllib.request.urlopen(urllib.request.Request(url + path, data), timeout=5) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


def canary(name: str, url: str, **env: str) -> tuple[int, str]:
    done = subprocess.run(
        [sys.executable, str(SDK / "canaries" / name / "canary.py")],
        env={**os.environ, "PYTHONPATH": str(SDK / "python/src"), "TARGET_URL": url, **env},
        capture_output=True, text=True, check=False, timeout=60,
    )  # fmt: skip
    return done.returncode, done.stdout + done.stderr


STEPS = ["Open home page", "Search product", "Add to cart", "Open cart", "Enter card", "Pay", "See receipt"]
FAULTS = [
    ({}, None, ""),
    ({"payments": "502"}, "Pay", "payment service answered 502"),
    ({"search": "empty"}, "Search product", "search for 'lamp' found nothing"),
    ({"all": "down"}, "Open home page", "answered 503"),
]


def check(name: str, shop: str, faults: dict[str, str], broken: str | None, reason: str) -> None:
    assert send(shop, "/admin/faults", faults)[0] == 200
    code, out = canary(name, shop)
    assert code == (1 if broken else 0), out
    lines = [line.strip() for line in out.splitlines()]
    want = STEPS[: STEPS.index(broken) + 1] if broken else STEPS
    assert [line for line in lines if line in STEPS] == want, out
    assert sum(line.startswith("failed, ") for line in lines) == bool(broken)
    if broken:
        assert reason in next(line for line in lines if line.startswith("failed, ")), out


@pytest.mark.parametrize(("faults", "broken", "reason"), FAULTS)
def test_http(shop: str, faults: dict[str, str], broken: str | None, reason: str) -> None:
    check("http", shop, faults, broken, reason)


def test_slow_payment(shop: str) -> None:
    send(shop, "/admin/faults", {"payments": "slow"})
    code, out = canary("http", shop)
    assert code == 1
    assert "failed, 50" in out and "POST /api/orders: no answer in 5 s" in out


def test_login(shop: str) -> None:
    code, out = canary("http", shop, SHOP_PASSWORD="secret")
    assert code == 0 and "Log in" in out
    assert "secret" not in out
    code, out = canary("http", shop, SHOP_PASSWORD="wrong")
    assert code == 1 and "wrong user or password" in out


def test_shop_is_away() -> None:
    code, out = canary("http", "http://127.0.0.1:1")
    assert code == 1 and "Connection refused" in out


@pytest.mark.parametrize(
    ("faults", "broken", "reason"), [f if f[1] != "Open home page" else (f[0], f[1], "shop is down") for f in FAULTS]
)
def test_browser(shop: str, faults: dict[str, str], broken: str | None, reason: str) -> None:
    pytest.importorskip("playwright")
    if os.environ.get("SKIP_BROWSER"):
        pytest.skip("SKIP_BROWSER is set")
    check("browser", shop, faults, broken, reason)


def test_faults_are_checked(shop: str) -> None:
    assert send(shop, "/admin/faults", {"payments": "x"})[0] == 400
    assert send(shop, "/admin/faults", {"payments": "slow"}) == (200, {"faults": {"payments": "slow"}})
    assert send(shop, "/admin/faults")[1]["faults"] == {"payments": "slow"}
    assert send(shop, "/admin/faults", {}) == (200, {"faults": {}})


def test_shop_refuses_nonsense(shop: str) -> None:
    assert send(shop, "/api/cards", {"number": "1234"})[0] == 422
    assert send(shop, "/api/orders", {"cart_id": "x", "card_id": "y"})[0] == 404
    assert send(shop, "/api/carts/nope")[0] == 404
    assert send(shop, "/api/nope")[0] == 404
