# notifier

Сервис отслеживает результаты запусков и доставляет уведомления об инцидентах и восстановлении в Telegram, Slack и HTTP-обработчики.

## Как устроен

| Пакет | Что делает |
| --- | --- |
| `cmd/cg-notifier` | настройки и сборка |
| `internal/alert` | читает журнал итогов. Решение принимает чистая функция `Decide` от последних итогов расписания |
| `internal/delivery` | очередь отправок в базе. До шести попыток: сразу, через 10 с, 30 с, 2 мин, 10 мин, 30 мин |
| `internal/send` | Telegram, Slack и webhook |
| `internal/channel` | каналы, их токены и ключи зашифрованы |
| `internal/api` | методы |

Пишем, когда неудач подряд стало столько, сколько просили, и ещё раз, когда заработало. Между ними молчим. Неудачи это `FAILED`, `TIMED_OUT`, `ERROR` и `LOST`: если проверка не состоялась, об этом тоже надо знать. `SKIPPED` и запуски вручную не считаются.

## Методы

| Метод `ChannelService` | Право |
| --- | --- |
| `CreateChannel`, `UpdateChannel`, `DeleteChannel` | `channels:write` |
| `TestChannel`: пробное сообщение сразу, возвращает ответ получателя | `channels:write` |
| `ListChannels`, `ListDeliveries`: журнал отправок | `channels:read` |

## Webhook

Обработчик получает POST с JSON и заголовками `Idempotency-Key` и `X-CanaryGuard-Signature`. Проверяйте подпись по исходным байтам тела запроса до разбора JSON.

```python
import hashlib
import hmac

expected = "sha256=" + hmac.new(key, body, hashlib.sha256).hexdigest()
if not hmac.compare_digest(expected, request.headers.get("X-CanaryGuard-Signature", "")):
    raise PermissionError("Invalid webhook signature")
```

## Данные

Схема `notifier` в базе управления: `channels`, `results` (последние итоги расписаний), `incidents` (о чём канал уже знает), `deliveries`, `cursor`. Журнал отправок живёт 30 дней. [Миграция](migrations/00001_init.sql).

## Технологии

Go, Connect, pgx и goose (Postgres), стандартный `net/http` для отправки. Библиотек Telegram и Slack нет: там по одному запросу.

## Настройки

| Переменная | По умолчанию | Зачем |
| --- | --- | --- |
| `DATABASE_URL` | | база управления |
| `SCHEDULER_URL`, `CONTROL_URL` | | журнал итогов, имя сценария |
| `SEAL_KEY` | | шифрование токенов каналов |
| `PUBLIC_URL` | | адрес интерфейса для ссылок в сообщениях |
| `TELEGRAM_API_URL` | `https://api.telegram.org` | свой адрес, если Telegram с сервера недоступен |
| `PARALLEL_DELIVERIES` | `4` | сколько отправок сразу |
| `ALLOW_PRIVATE_TARGETS` | `false` | пускать во внутреннюю сеть, только для тестового стенда |
| `TOKEN_PUBLIC_KEY`, `SERVICE_TOKEN`, `ADDR` | | [общие для всех](../common/README.md#общие-настройки) |

## Проверить

Выполните команды из корня проекта. После `make test-env` выполните напечатанную команду `export` в том же терминале.

```bash
make test-env
CI=1 make check test MODULE=notifier
make e2e ONLY=3                     # сломали оплату: пришло одно, починили: второе
```

Чтобы проверить отдельный канал, откройте **Alerts**, выберите канал и нажмите **Test**.

## Гарантии доставки

Решение об уведомлении, запись в очереди отправок и позиция в журнале сохраняются в одной транзакции. При сбое до фиксации сервис перечитывает событие. После фиксации доставку продолжает обработчик очереди.

Если получатель принял сообщение и ответ потерялся, повторная попытка может создать дубликат. Обработчик webhook может распознать повтор по `Idempotency-Key`.

Сервис проверяет IP-адрес при установлении соединения после разрешения DNS. По умолчанию частные адреса заблокированы, HTTP-перенаправления отключены. Реализация находится в [guard.go](internal/send/guard.go).
