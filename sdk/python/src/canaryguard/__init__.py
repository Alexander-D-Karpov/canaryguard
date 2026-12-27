"""Рассказывает платформе CanaryGuard, что происходит внутри теста.

    from canaryguard import log, scenario, step

    @step("Log in")
    def log_in():
        log.info("POST /api/login")

    @scenario("Checkout")
    def checkout():
        log_in()

    if __name__ == "__main__":
        checkout.run()

Под агентом события уходят на платформу. Без него, на своей машине, печатаются
деревом в консоль.
"""

from canaryguard._api import LogHandler, attach, heartbeat, log
from canaryguard._spans import milestone, scenario, step

__all__ = ["LogHandler", "attach", "heartbeat", "log", "milestone", "scenario", "step"]
__version__ = "1.0.0"
