"""Проходит путь покупателя в настоящем браузере. Если шаг упал, прикладывает
снимок страницы и сетевой журнал.

TARGET_URL        адрес магазина
STEP_DELAY        пауза между шагами в секундах, чтобы было время посмотреть
"""

from __future__ import annotations

import os
import tempfile
from collections.abc import Iterator
from contextlib import contextmanager
from pathlib import Path

from canaryguard import attach, heartbeat, log, milestone, scenario, step
from playwright.sync_api import Browser, Error, Page, Request, expect, sync_playwright

TARGET = os.environ.get("TARGET_URL", "http://shop:8000").rstrip("/")
DELAY = float(os.environ.get("STEP_DELAY", "0"))
TIMEOUT = 5000  # мс
CARD = "4242 4242 4242 4242"


@contextmanager
def open_page(browser: Browser) -> Iterator[Page]:
    """Даёт страницу, а при неудаче прикладывает снимок и .har. Журнал браузер
    дописывает, только когда закрывают контекст."""
    har = Path(tempfile.mkdtemp()) / "network.har"
    context = browser.new_context(record_har_path=har, viewport={"width": 1280, "height": 800})
    context.set_default_timeout(TIMEOUT)
    page = context.new_page()
    page.on("console", lambda m: log.debug("console: %s", m.text))
    page.on("requestfailed", lambda r: log.warning("%s %s failed", r.method, r.url))
    page.on("requestfinished", log_request)
    try:
        yield page
    except BaseException:
        context.close()
        attach(har)
        raise
    context.close()


def log_request(request: Request) -> None:
    response = request.response()
    if request.resource_type in ("document", "fetch", "xhr") and response is not None:
        log.info("%s %s %d", request.method, request.url, response.status)


def snapshot(name: str, page: Page) -> None:
    """Снимок только помогает разобраться. Не вышел, значит обойдёмся: зависшая
    страница не должна подменить настоящую причину сбоя."""
    try:
        attach(f"{name}.png", page.screenshot())
    except Error as e:
        log.warning("no screenshot: %s", str(e).partition("\n")[0])


@contextmanager
def visible_step(name: str, page: Page) -> Iterator[None]:
    """Шаг, который при падении прикладывает снимок к себе."""
    with step(name):
        try:
            yield
        except AssertionError:
            snapshot(name, page)
            raise
        except Exception as e:
            snapshot(name, page)
            raise AssertionError(str(e).partition("\n")[0]) from e
        if DELAY:
            heartbeat()
            page.wait_for_timeout(DELAY * 1000)


def no_error(page: Page) -> None:
    """Магазин показывает ошибку на самой странице: достаём её текст."""
    error = page.locator("p.error")
    assert error.count() == 0, error.first.inner_text()


@scenario("Checkout in a browser")
def checkout() -> None:
    log.info("checking %s", TARGET)
    with sync_playwright() as p:
        # Обычный /dev/shm в контейнере мал, поэтому общую память держим на диске.
        browser = p.chromium.launch(args=["--disable-dev-shm-usage"])
        with open_page(browser) as page:
            with milestone("Storefront"):
                with visible_step("Open home page", page):
                    page.goto(TARGET + "/")
                    no_error(page)
                    expect(page.get_by_role("heading", name="Everything for home")).to_be_visible()
                with visible_step("Search product", page):
                    page.get_by_label("Search").fill("lamp")
                    page.get_by_role("button", name="Search").click()
                    assert page.get_by_text("Nothing found").count() == 0, "search for 'lamp' found nothing"
                    expect(page.get_by_role("listitem").first).to_contain_text("lamp")
            with milestone("Cart"):
                with visible_step("Add to cart", page):
                    page.get_by_role("button", name="Add to cart").first.click()
                    no_error(page)
                with visible_step("Open cart", page):
                    page.goto(TARGET + "/cart")
                    expect(page.get_by_role("listitem")).to_have_count(1)
            with milestone("Payment"):
                with visible_step("Enter card", page):
                    page.get_by_role("link", name="Check out").click()
                    page.get_by_label("Card number").fill(CARD)
                with visible_step("Pay", page):
                    page.get_by_role("button", name="Pay").click()
                    no_error(page)
                with visible_step("See receipt", page):
                    expect(page.get_by_role("heading", name="Thank you")).to_be_visible()
                    snapshot("receipt", page)
        browser.close()


if __name__ == "__main__":
    checkout.run()
