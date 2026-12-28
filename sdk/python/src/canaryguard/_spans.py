"""Сценарий, этап и шаг: и декоратор, и блок with."""

from __future__ import annotations

import asyncio
import functools
import inspect
import signal
import sys
import threading
import time
import traceback
from collections import Counter
from collections.abc import Callable
from contextvars import ContextVar, Token
from types import FrameType, TracebackType
from typing import Any, Generic, Literal, NoReturn, ParamSpec, TypeVar, cast

from canaryguard import _report

P = ParamSpec("P")
R = TypeVar("R")
F = TypeVar("F", bound=Callable[..., Any])

milestone_now: ContextVar[str] = ContextVar("canaryguard_milestone", default="")
step_now: ContextVar[str] = ContextVar("canaryguard_step", default="")

_names: Counter[tuple[str, str]] = Counter()
_names_lock = threading.Lock()


class Terminated(SystemExit):
    """Пришёл SIGTERM. Шаг, на котором это случилось, упавшим не считаем: почему
    запуск остановили, знает агент."""


def _unique(milestone: str, name: str) -> str:
    with _names_lock:
        _names[milestone, name] += 1
        n = _names[milestone, name]
    return name if n == 1 else f"{name} #{n}"


class _Span:
    """Блок with, который годится и как декоратор. Каждый вызов функции получает
    свой блок, поэтому её можно звать из разных потоков."""

    _kind: Literal["scenario", "milestone", "step"]

    def __init__(self, name: str) -> None:
        if not name.strip():
            raise ValueError(f"{self._kind} needs a name")
        self._name = name
        self._shown = name
        self._milestone = ""
        self._began = 0.0
        self._token: Token[str] | None = None

    def __call__(self, func: F) -> F:
        kind, name = type(self), self._name
        if inspect.iscoroutinefunction(func):

            @functools.wraps(func)
            async def wait(*args: Any, **kwargs: Any) -> Any:
                with kind(name):
                    return await func(*args, **kwargs)

            return cast(F, wait)

        @functools.wraps(func)
        def call(*args: Any, **kwargs: Any) -> Any:
            with kind(name):
                return func(*args, **kwargs)

        return cast(F, call)

    def __enter__(self) -> None:
        self._enter()
        self._began = time.monotonic()
        _report.reporter().start(self._kind, self._shown, self._milestone)

    def __exit__(self, kind: type[BaseException] | None, error: BaseException | None, tb: TracebackType | None) -> None:
        ms = round((time.monotonic() - self._began) * 1000)
        if error is None:
            _report.reporter().finish(self._kind, self._shown, self._milestone, ms)
        elif not isinstance(error, Terminated):
            self._failed(error, ms)
        if self._token is not None:
            self._token.var.reset(self._token)
            self._token = None

    def _enter(self) -> None:
        pass

    def _failed(self, error: BaseException, ms: int) -> None:
        _log_once(error)


class step(_Span):
    """Самая маленькая часть теста: одно действие с проверкой."""

    _kind = "step"

    def _enter(self) -> None:
        self._milestone = milestone_now.get()
        self._shown = _unique(self._milestone, self._name)
        self._token = step_now.set(self._shown)

    def _failed(self, error: BaseException, ms: int) -> None:
        _log_once(error)
        _report.reporter().fail(self._shown, self._milestone, ms, describe(error))


class milestone(_Span):
    """Этап: несколько шагов с общим смыслом."""

    _kind = "milestone"

    def _enter(self) -> None:
        self._token = milestone_now.set(self._name)


class _Scenario(_Span):
    _kind = "scenario"


class Runnable(Generic[P, R]):
    """Функция сценария. Вызов выполняет её, run() ещё и завершает процесс с
    нужным кодом."""

    def __init__(self, func: Callable[P, R], name: str) -> None:
        self._func = func
        self._name = name
        functools.update_wrapper(self, func)

    def __call__(self, *args: P.args, **kwargs: P.kwargs) -> R:
        if inspect.iscoroutinefunction(self._func):
            return cast(R, self._wait(*args, **kwargs))
        with _Scenario(self._name):
            return self._func(*args, **kwargs)

    async def _wait(self, *args: Any, **kwargs: Any) -> Any:
        with _Scenario(self._name):
            return await cast(Any, self._func)(*args, **kwargs)

    def run(self, *args: P.args, **kwargs: P.kwargs) -> NoReturn:
        """Выполняет сценарий и выходит: 0 если прошёл, 1 если упал."""
        _catch_sigterm()
        code = 0
        try:
            result = self(*args, **kwargs)
            if inspect.iscoroutine(result):
                asyncio.run(result)
        except SystemExit as e:
            code = e.code if isinstance(e.code, int) else int(e.code is not None)
        except KeyboardInterrupt:
            code = 130
        except Exception:
            code = 1  # что случилось, уже в логе
        _report.close()
        sys.exit(code)


class scenario:
    """Весь тест целиком."""

    def __init__(self, name: str) -> None:
        self._span = _Scenario(name)
        self._name = name

    def __call__(self, func: Callable[P, R]) -> Runnable[P, R]:
        return Runnable(func, self._name)

    def __enter__(self) -> None:
        self._span.__enter__()

    def __exit__(self, kind: type[BaseException] | None, error: BaseException | None, tb: TracebackType | None) -> None:
        self._span.__exit__(kind, error, tb)


def _catch_sigterm() -> None:
    """Агент останавливает тест сигналом. Превращаем его в исключение, чтобы
    выполнились finally и успели уйти события."""
    if threading.current_thread() is not threading.main_thread() or signal.getsignal(signal.SIGTERM) != signal.SIG_DFL:
        return

    def stop(number: int, frame: FrameType | None) -> None:
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        raise Terminated(128 + number)

    signal.signal(signal.SIGTERM, stop)


def describe(error: BaseException) -> str:
    """Короткий текст ошибки для списка шагов и уведомлений: первая строка.
    Остальное есть в логе вместе со стеком."""
    text = str(error).strip().partition("\n")[0][:500]
    if isinstance(error, AssertionError):
        if text:
            return text
        frames = traceback.extract_tb(error.__traceback__)
        return (frames[-1].line if frames else "") or "assertion failed"
    name = type(error).__name__
    return f"{name}: {text}" if text else name


def _log_once(error: BaseException) -> None:
    """Пишет стек один раз, хотя исключение проходит через несколько блоков."""
    if getattr(error, "_canaryguard_logged", False):
        return
    try:
        error._canaryguard_logged = True  # type: ignore[attr-defined]
    except AttributeError:
        return
    if isinstance(error, (KeyboardInterrupt, SystemExit)):
        return
    # Кадры самого SDK человеку ни к чему.
    frames = [f for f in traceback.extract_tb(error.__traceback__) if f.filename != __file__]
    text = "Traceback (most recent call last):\n" + "".join(traceback.format_list(frames))
    text += "".join(traceback.format_exception_only(error))
    _report.reporter().log("ERROR", text.rstrip(), (milestone_now.get(), step_now.get()))
