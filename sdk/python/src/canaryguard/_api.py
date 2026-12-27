"""Логи, файлы и признак жизни."""

from __future__ import annotations

import logging
import os
import traceback

from canaryguard import _report
from canaryguard._sender import warn
from canaryguard._spans import milestone_now, step_now

MAX_FILE = 20 * 1024 * 1024


def _place() -> _report.Place:
    return milestone_now.get(), step_now.get()


class _Log:
    """Строки лога с привязкой к шагу. Аргументы как у модуля logging."""

    def debug(self, text: str, *args: object) -> None:
        self._write("DEBUG", text, args)

    def info(self, text: str, *args: object) -> None:
        self._write("INFO", text, args)

    def warning(self, text: str, *args: object) -> None:
        self._write("WARN", text, args)

    def error(self, text: str, *args: object) -> None:
        self._write("ERROR", text, args)

    def exception(self, text: str, *args: object) -> None:
        """Ошибка со стеком текущего исключения."""
        self._write("ERROR", text + "\n%s", (*args, traceback.format_exc().rstrip()))

    @staticmethod
    def _write(level: _report.Level, text: str, args: tuple[object, ...]) -> None:
        if args:
            try:
                text = text % args
            except (TypeError, ValueError):
                text = f"{text} {args}"  # опечатка в формате не должна ронять тест
        _report.reporter().log(level, text, _place())


log = _Log()


class LogHandler(logging.Handler):
    """Направляет обычный logging в лог запуска:

    logging.getLogger().addHandler(LogHandler())
    """

    def emit(self, record: logging.LogRecord) -> None:
        level: _report.Level = "DEBUG"
        if record.levelno >= logging.ERROR:
            level = "ERROR"
        elif record.levelno >= logging.WARNING:
            level = "WARN"
        elif record.levelno >= logging.INFO:
            level = "INFO"
        try:
            _report.reporter().log(level, self.format(record), _place())
        except Exception:
            self.handleError(record)


def attach(path: str | os.PathLike[str], data: bytes | str | None = None) -> None:
    """Прикладывает к текущему шагу файл, до 20 МБ.

    attach("shot.png")               файл с диска
    attach("reply.json", response)   содержимое из памяти
    """
    name = os.path.basename(os.fspath(path)) or "file"
    if data is None:
        try:
            with open(path, "rb") as f:
                data = f.read(MAX_FILE + 1)
        except OSError as e:
            # Тест проверяет сервис, а не диск: пропавший файл это не его ошибка.
            warn(f"cannot attach {name}: {e}")
            log.warning("cannot attach %s: %s", name, e)
            return
    if isinstance(data, str):
        data = data.encode("utf-8", "replace")
    if len(data) > MAX_FILE:
        log.warning("%s is larger than %d MB and is not attached", name, MAX_FILE >> 20)
        return
    _report.reporter().attach(name, data, _place())


def heartbeat() -> None:
    """Говорит агенту, что тест жив. Зовите в долгом шаге, который ничего не
    пишет. Само это не происходит: зависший тест выглядел бы живым."""
    _report.reporter().heartbeat()


__all__ = ["LogHandler", "attach", "heartbeat", "log"]
