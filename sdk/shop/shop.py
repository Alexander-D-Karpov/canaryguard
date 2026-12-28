"""Тестовый магазин: каталог, поиск, корзина и оплата. Есть что ломать.

Поломки включает POST /admin/faults, например {"payments": "502"}. Пустой
объект чинит всё. Данные живут в памяти.
"""

from __future__ import annotations

import html
import json
import os
import re
import secrets
import signal
import threading
import time
from collections import OrderedDict
from collections.abc import Callable
from http import HTTPStatus
from http.cookies import SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any
from urllib.parse import parse_qs, urlsplit

PRODUCTS: list[dict[str, Any]] = [
    {"id": 1, "name": "Yellow lamp", "price": 3900, "about": "A desk lamp with a warm light."},
    {"id": 2, "name": "Oak table", "price": 24900, "about": "A solid table for four."},
    {"id": 3, "name": "Wool blanket", "price": 5900, "about": "Big enough for two."},
    {"id": 4, "name": "Bird feeder", "price": 1900, "about": "For canaries and everyone else."},
    {"id": 5, "name": "Paper lamp", "price": 2900, "about": "Folds flat."},
]
FAULTS = {
    "payments": {"502": "payment service answers 502", "slow": "payment takes 10 seconds"},
    "search": {"empty": "search finds nothing"},
    "all": {"down": "every page answers 503"},
}
SLOW_SECONDS = 10
KEEP = 5000  # корзин и заказов каждого вида


class Problem(Exception):
    def __init__(self, status: int, text: str) -> None:
        super().__init__(text)
        self.status = status


class Shelf(OrderedDict[str, dict[str, Any]]):
    """Словарь, который забывает старое."""

    def add(self, item: dict[str, Any]) -> dict[str, Any]:
        self[item["id"]] = item
        while len(self) > KEEP:
            self.popitem(last=False)
        return item

    def need(self, key: str, what: str) -> dict[str, Any]:
        if key not in self:
            raise Problem(404, f"{what} {key} not found")
        return self[key]


class Shop:
    def __init__(self, password: str) -> None:
        self.password = password
        self.lock = threading.Lock()
        self.faults: dict[str, str] = {}
        self.carts = Shelf()
        self.cards = Shelf()
        self.orders = Shelf()

    def set_faults(self, new: dict[str, Any]) -> dict[str, str]:
        for name, value in new.items():
            if str(value) not in FAULTS.get(name, {}):
                raise Problem(400, f"unknown fault {name}={value}, known are {json.dumps(FAULTS)}")
        self.faults = {k: str(v) for k, v in new.items()}
        return self.faults

    def search(self, query: str) -> list[dict[str, Any]]:
        if query and self.faults.get("search") == "empty":
            return []
        return [p for p in PRODUCTS if query.lower() in p["name"].lower()]

    @staticmethod
    def product(number: object) -> dict[str, Any]:
        for p in PRODUCTS:
            if str(p["id"]) == str(number):
                return p
        raise Problem(404, f"product {number} not found")

    def new_cart(self) -> dict[str, Any]:
        with self.lock:
            return self.carts.add({"id": secrets.token_hex(8), "items": [], "total": 0})

    def add_to_cart(self, cart_id: str, product_id: object) -> dict[str, Any]:
        product = self.product(product_id)
        with self.lock:
            cart = self.carts.need(cart_id, "cart")
            cart["items"].append({"product_id": product["id"], "name": product["name"], "price": product["price"]})
            cart["total"] = sum(i["price"] for i in cart["items"])
            return cart

    def add_card(self, number: object) -> dict[str, Any]:
        digits = re.sub(r"\D", "", str(number))
        if len(digits) != 16 or not luhn(digits):
            raise Problem(422, "card number is not valid")
        with self.lock:
            return self.cards.add({"id": secrets.token_hex(8), "last4": digits[-4:]})

    def pay(self, cart_id: str, card_id: str) -> dict[str, Any]:
        fault = self.faults.get("payments")
        if fault == "slow":
            time.sleep(SLOW_SECONDS)
        if fault == "502":
            raise Problem(502, "payment service answered 502")
        with self.lock:
            cart = self.carts.need(cart_id, "cart")
            card = self.cards.need(card_id, "card")
            if not cart["items"]:
                raise Problem(409, "cart is empty")
            order = {
                "id": secrets.token_hex(4),
                "total": cart["total"],
                "items": cart["items"],
                "card": card["last4"],
                "status": "paid",
            }
            self.carts.pop(cart_id)
            return self.orders.add(order)


def luhn(digits: str) -> bool:
    total = 0
    for i, c in enumerate(reversed(digits)):
        n = int(c) * (2 if i % 2 else 1)
        total += n - 9 if n > 9 else n
    return total % 10 == 0


def money(cents: int) -> str:
    return f"${cents / 100:.2f}"


STYLE = """
body{font:16px/1.5 system-ui,sans-serif;max-width:44rem;margin:0 auto;padding:1.5rem;color:#1a1a1a;background:#fff}
header{display:flex;gap:1.5rem;align-items:baseline;border-bottom:1px solid #ddd;padding-bottom:.75rem;margin-bottom:1.5rem}
header a{color:inherit}h1{font-size:1.5rem}ul{list-style:none;padding:0}li{display:flex;gap:1rem;align-items:center;padding:.6rem 0;border-bottom:1px solid #eee}
li span{flex:1}input{font:inherit;padding:.4rem .6rem;border:1px solid #999;border-radius:4px}
button{font:inherit;padding:.4rem 1rem;border:0;border-radius:4px;background:#1a1a1a;color:#fff;cursor:pointer}
label{display:block;margin:.75rem 0}label input{display:block;width:16rem}.error{color:#b00020}
"""


def page(title: str, body: str) -> bytes:
    return (
        f"<!doctype html><html lang=en><meta charset=utf-8><meta name=viewport content='width=device-width'>"
        f"<link rel=icon href='data:,'><title>{html.escape(title)}</title><style>{STYLE}</style>"
        f"<header><b><a href=/>Canary shop</a></b><a href=/cart>Cart</a></header><h1>{html.escape(title)}</h1>{body}</html>"
    ).encode()


Reply = tuple[int, dict[str, str], bytes]


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    shop: Shop

    def log_message(self, *args: object) -> None:
        pass

    def do_GET(self) -> None:
        self.answer("GET")

    def do_POST(self) -> None:
        self.answer("POST")

    def answer(self, method: str) -> None:
        url = urlsplit(self.path)
        body = self.rfile.read(min(int(self.headers.get("Content-Length") or 0), 1 << 20))
        api = url.path.startswith(("/api/", "/admin/"))
        try:
            if self.shop.faults.get("all") == "down" and not url.path.startswith("/admin/") and url.path != "/healthz":
                raise Problem(503, "shop is down")
            status, headers, reply = self.route(method, url.path, parse_qs(url.query), body)
        except Problem as e:
            headers = {}
            status = e.status
            reply = (
                json.dumps({"error": str(e)}).encode()
                if api
                else page("Something went wrong", f"<p class=error>{html.escape(str(e))}")
            )
        self.send_response(status)
        self.send_header("Content-Type", "application/json" if api else "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(reply)))
        for k, v in headers.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(reply)

    def route(self, method: str, path: str, query: dict[str, list[str]], body: bytes) -> Reply:
        for verb, pattern, handler in ROUTES:
            if verb == method and (m := re.fullmatch(pattern, path)):
                return handler(self, *m.groups(), query=query, body=body)
        raise Problem(404, f"no page {path}")

    @staticmethod
    def json(value: object, status: int = 200) -> Reply:
        return status, {}, json.dumps(value).encode()

    @staticmethod
    def parse(body: bytes) -> dict[str, Any]:
        try:
            value = json.loads(body or b"{}")
        except ValueError:
            raise Problem(400, "body is not JSON") from None
        if not isinstance(value, dict):
            raise Problem(400, "body is not an object")
        return value

    def health(self, **_: Any) -> Reply:
        return self.json({"ok": True})

    def get_faults(self, **_: Any) -> Reply:
        return self.json({"faults": self.shop.faults, "known": FAULTS})

    def post_faults(self, *, body: bytes, **_: Any) -> Reply:
        return self.json({"faults": self.shop.set_faults(self.parse(body))})

    def api_login(self, *, body: bytes, **_: Any) -> Reply:
        given = self.parse(body)
        if given.get("user") != "demo" or not secrets.compare_digest(str(given.get("password")), self.shop.password):
            raise Problem(401, "wrong user or password")
        return self.json({"user": "demo", "session": secrets.token_hex(8)})

    def api_products(self, *, query: dict[str, list[str]], **_: Any) -> Reply:
        return self.json({"products": self.shop.search(query.get("q", [""])[0])})

    def api_new_cart(self, **_: Any) -> Reply:
        return self.json(self.shop.new_cart(), 201)

    def api_cart(self, cart_id: str, **_: Any) -> Reply:
        return self.json(self.shop.carts.need(cart_id, "cart"))

    def api_add(self, cart_id: str, *, body: bytes, **_: Any) -> Reply:
        return self.json(self.shop.add_to_cart(cart_id, self.parse(body).get("product_id")), 201)

    def api_card(self, *, body: bytes, **_: Any) -> Reply:
        return self.json(self.shop.add_card(self.parse(body).get("number")), 201)

    def api_pay(self, *, body: bytes, **_: Any) -> Reply:
        given = self.parse(body)
        return self.json(self.shop.pay(str(given.get("cart_id")), str(given.get("card_id"))), 201)

    def api_order(self, order_id: str, **_: Any) -> Reply:
        return self.json(self.shop.orders.need(order_id, "order"))

    def cart_cookie(self) -> dict[str, Any] | None:
        cookie = SimpleCookie(self.headers.get("Cookie", ""))
        return self.shop.carts.get(cookie["cart"].value) if "cart" in cookie else None

    @staticmethod
    def go(address: str, cookie: str = "") -> Reply:
        headers = {"Location": address}
        if cookie:
            headers["Set-Cookie"] = cookie
        return HTTPStatus.SEE_OTHER, headers, b""

    @staticmethod
    def form(body: bytes) -> dict[str, str]:
        return {k: v[0] for k, v in parse_qs(body.decode("utf-8", "replace")).items()}

    def home(self, *, query: dict[str, list[str]], **_: Any) -> Reply:
        q = query.get("q", [""])[0]
        found = self.shop.search(q)
        rows = "".join(
            f"<li><span>{html.escape(p['name'])}</span>{money(p['price'])}"
            f"<form method=post action=/cart><input type=hidden name=product_id value={p['id']}><button>Add to cart</button></form>"
            for p in found
        )
        search = f"<form><input name=q aria-label=Search value='{html.escape(q)}' placeholder=Search> <button>Search</button></form>"
        return 200, {}, page("Everything for home", search + (f"<ul>{rows}</ul>" if found else "<p>Nothing found"))

    def show_cart(self, **_: Any) -> Reply:
        cart = self.cart_cookie()
        if not cart or not cart["items"]:
            return 200, {}, page("Cart", "<p>Your cart is empty")
        rows = "".join(f"<li><span>{html.escape(i['name'])}</span>{money(i['price'])}" for i in cart["items"])
        return (
            200,
            {},
            page("Cart", f"<ul>{rows}</ul><p>Total: <b>{money(cart['total'])}</b><p><a href=/checkout>Check out</a>"),
        )

    def post_cart(self, *, body: bytes, **_: Any) -> Reply:
        cart = self.cart_cookie() or self.shop.new_cart()
        self.shop.add_to_cart(cart["id"], self.form(body).get("product_id"))
        return self.go("/cart", f"cart={cart['id']}; Path=/; HttpOnly; SameSite=Lax")

    def checkout(self, **_: Any) -> Reply:
        cart = self.cart_cookie()
        if not cart:
            return self.go("/cart")
        form = (
            "<form method=post action=/checkout><label>Card number<input name=number inputmode=numeric autocomplete=off></label>"
            f"<button>Pay {money(cart['total'])}</button></form>"
        )
        return 200, {}, page("Checkout", form)

    def post_checkout(self, *, body: bytes, **_: Any) -> Reply:
        cart = self.cart_cookie()
        if not cart:
            return self.go("/cart")
        card = self.shop.add_card(self.form(body).get("number"))
        order = self.shop.pay(cart["id"], card["id"])
        return self.go(f"/orders/{order['id']}")

    def show_order(self, order_id: str, **_: Any) -> Reply:
        order = self.shop.orders.need(order_id, "order")
        body = f"<p>Order <b>{order_id}</b> is paid<p>Total: {money(order['total'])}, card ending {order['card']}"
        return 200, {}, page("Thank you", body)


ROUTES: list[tuple[str, str, Callable[..., Reply]]] = [
    ("GET", "/healthz", Handler.health),
    ("GET", "/admin/faults", Handler.get_faults),
    ("POST", "/admin/faults", Handler.post_faults),
    ("POST", "/api/login", Handler.api_login),
    ("GET", "/api/products", Handler.api_products),
    ("POST", "/api/carts", Handler.api_new_cart),
    ("GET", r"/api/carts/(\w+)", Handler.api_cart),
    ("POST", r"/api/carts/(\w+)/items", Handler.api_add),
    ("POST", "/api/cards", Handler.api_card),
    ("POST", "/api/orders", Handler.api_pay),
    ("GET", r"/api/orders/(\w+)", Handler.api_order),
    ("GET", "/", Handler.home),
    ("GET", "/cart", Handler.show_cart),
    ("POST", "/cart", Handler.post_cart),
    ("GET", "/checkout", Handler.checkout),
    ("POST", "/checkout", Handler.post_checkout),
    ("GET", r"/orders/(\w+)", Handler.show_order),
]


def serve(port: int, password: str = "demo-password") -> ThreadingHTTPServer:
    handler = type("BoundHandler", (Handler,), {"shop": Shop(password)})
    server = ThreadingHTTPServer(("", port), handler)
    server.daemon_threads = True
    return server


if __name__ == "__main__":
    shop_server = serve(int(os.environ.get("PORT", "8000")), os.environ.get("SHOP_PASSWORD") or "demo-password")
    # shutdown ждёт serve_forever, поэтому зовём его из другого потока.
    signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=shop_server.shutdown).start())
    print(f"shop is listening on {shop_server.server_port}", flush=True)
    shop_server.serve_forever()
