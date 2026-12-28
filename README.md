# CanaryGuard

CanaryGuard запускает проверки веб-сервисов в Docker по cron или вручную. Шаги и логи видны в реальном времени. Уведомления о сбоях и восстановлении приходят в Telegram, Slack или через webhook.

[Веб-интерфейс](https://canary.akarpov.ru/) · [Swagger UI](https://canary.akarpov.ru/docs/) · [Go-модули](https://go.akarpov.ru/canaryguard) · [Участники](https://github.com/Alexander-D-Karpov/canaryguard/graphs/contributors)

## Локальный запуск

Нужны Git, make, Docker с Compose и Buildx, 4 ГБ памяти и свободные порты `8090` и `8091`.

```bash
git clone --branch v1.0.0 --depth 1 https://github.com/Alexander-D-Karpov/canaryguard.git
cd canaryguard
make up
make demo
make smoke
```

Войдите на [localhost:8090](http://localhost:8090/) под именем `admin`. Чтобы посмотреть пароль, выполните `grep '^ADMIN_PASSWORD=' .env`.

Сценарий **Demo → Checkout** раз в минуту проверяет покупку в тестовом магазине. Успешный запуск получает статус **Passed** и сохраняет чек `receipt.json` со значением `paid` в поле `status`.

## Как проходит проверка

Агент запрашивает задание у `scheduler` и запускает контейнер с ограничениями по CPU, памяти и времени. Если связь прерывается, агент сохраняет данные на диске и отправляет их после подключения.

![Итог запуска поступает из scheduler в history и notifier. Сервис telemetry передаёт события в history, файлы в S3.](docs/img/run-flow.svg)

## Команды

- `make smoke` проверяет запуск по расписанию и получение событий.
- `make logs SERVICE=agent` показывает логи агента.
- `make down` останавливает стенд с сохранением данных.
- `make setup && make verify` устанавливает зависимости и запускает [проверки кода](docs/testing.md).
- `make e2e` проверяет 14 сценариев на отдельном стенде, включая обрыв связи и отказ S3.

## Агент на другой машине

[Подключите агента через Compose](deploy/README.md#агент-на-другой-машине) и укажите его пул в расписании сценария.

[Архитектура](docs/architecture.md) · [API](docs/api.md) · [Python SDK](https://github.com/Alexander-D-Karpov/canaryguard/blob/v1.0.0/sdk/python/README.md) · [Checkout](docs/demo.md) · [Развёртывание](docs/deploy.md)
