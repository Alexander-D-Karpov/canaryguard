"""Проверяет API магазина: от главной страницы до чека.

TARGET_URL        адрес магазина
SHOP_PASSWORD     если задан, сначала входит
STEP_DELAY        пауза между шагами в секундах, чтобы было время посмотреть
"""

from __future__ import annotations

import json
import os
import time
import urllib.error
import urllib.request
from typing import Any

from canaryguard import attach, heartbeat, log, milestone, scenario, step

TARGET = os.environ.get("TARGET_URL", "http://shop:8000").rstrip("/")
DELAY = float(os.environ.get("STEP_DELAY", "0"))
TIMEOUT = 5.0
CARD = "4242 4242 4242 4242"


def call(method: str, path: str, body: dict[str, object] | None = None, want: int = 200) -> bytes:
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(TARGET + path, data, {"Content-Type": "application/json"}, method=method)
    began = time.monotonic()
    reply: bytes
    try:
        with urllib.request.urlopen(request, timeout=TIMEOUT) as response:
            status, reply = response.status, response.read()
    except urllib.error.HTTPError as e:
        status, reply = e.code, e.read()
    except TimeoutError:
        raise AssertionError(f"{method} {path}: no answer in {TIMEOUT:g} s") from None
    except urllib.error.URLError as e:
        reason = f"no answer in {TIMEOUT:g} s" if isinstance(e.reason, TimeoutError) else e.reason
        raise AssertionError(f"{method} {path}: {reason}") from None
    log.info("%s %s %d, %d ms", method, path, status, (time.monotonic() - began) * 1000)
    if status != want:
        try:
            why = json.loads(reply)["error"]
        except (ValueError, KeyError, TypeError):
            why = f"answered {status}, expected {want}"
        raise AssertionError(why)
    return reply


def api(method: str, path: str, body: dict[str, object] | None = None, want: int = 200) -> Any:
    return json.loads(call(method, path, body, want))


def pause() -> None:
    """Ждёт и показывает агенту, что тест жив."""
    end = time.monotonic() + DELAY
    while (left := end - time.monotonic()) > 0:
        time.sleep(min(left, 1))
        heartbeat()


@milestone("Account")
def account(password: str) -> None:
    with step("Log in"):
        api("POST", "/api/login", {"user": "demo", "password": password})
        pause()


@milestone("Storefront")
def storefront() -> int:
    with step("Open home page"):
        assert b"Canary shop" in call("GET", "/"), "home page has no shop name"
        pause()
    with step("Search product"):
        found = api("GET", "/api/products?q=lamp")["products"]
        log.info("found %d products", len(found))
        assert found, "search for 'lamp' found nothing"
        pause()
    return int(found[0]["id"])


@milestone("Cart")
def cart(product: int) -> str:
    with step("Add to cart"):
        cart_id = str(api("POST", "/api/carts", {}, want=201)["id"])
        api("POST", f"/api/carts/{cart_id}/items", {"product_id": product}, want=201)
        pause()
    with step("Open cart"):
        content = api("GET", f"/api/carts/{cart_id}")
        assert len(content["items"]) == 1, f"cart has {len(content['items'])} items, expected 1"
        assert content["total"] > 0, "cart total is zero"
        pause()
    return cart_id


@milestone("Payment")
def payment(cart_id: str) -> None:
    with step("Enter card"):
        card = api("POST", "/api/cards", {"number": CARD}, want=201)
        pause()
    with step("Pay"):
        order = api("POST", "/api/orders", {"cart_id": cart_id, "card_id": card["id"]}, want=201)
        log.info("order %s, %s", order["id"], order["status"])
        pause()
    with step("See receipt"):
        receipt = api("GET", f"/api/orders/{order['id']}")
        attach("receipt.json", json.dumps(receipt, indent=2))
        assert receipt["status"] == "paid", f"order is {receipt['status']}, expected paid"


@scenario("Checkout")
def checkout() -> None:
    log.info("checking %s", TARGET)
    if password := os.environ.get("SHOP_PASSWORD"):
        account(password)
    payment(cart(storefront()))


if __name__ == "__main__":
    checkout.run()
