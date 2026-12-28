"""Съедает всю память. Нужна, чтобы показать: платформа отличает это от упавшей
проверки и называет причину."""

from __future__ import annotations

import time

from canaryguard import log, scenario, step


@scenario("Out of memory")
def eat() -> None:
    with step("Fill memory"):
        eaten: list[bytearray] = []
        while True:
            eaten.append(bytearray(8 << 20))
            log.info("%d MB", len(eaten) * 8)
            time.sleep(0.2)


if __name__ == "__main__":
    eat.run()
