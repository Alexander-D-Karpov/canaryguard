"""Зависает и молчит. Агент остановит её, когда кончится silence_timeout."""

from __future__ import annotations

import time

from canaryguard import log, scenario, step


@scenario("Hang")
def hang() -> None:
    with step("Open page"):
        log.info("page is open")
    with step("Wait for a reply"):
        log.info("the reply will never come")
        time.sleep(3600)


if __name__ == "__main__":
    hang.run()
