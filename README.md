# <img src="web/public/favicon.svg" width="36" height="36" align="top" alt=""> CanaryGuard

CanaryGuard запускает проверки веб-сервисов в Docker по cron или вручную. Шаги и логи видны в реальном времени. Уведомления о сбоях и восстановлении приходят в Telegram, Slack или через webhook.

[Запуск](#локальный-запуск) · [Веб-интерфейс](https://canary.akarpov.ru/) · [Swagger UI](https://canary.akarpov.ru/docs/) · [Go-модули](https://go.akarpov.ru/canaryguard)

![Checkout за час. График времени ответа и результаты каждого шага от входа в магазин до получения чека.](docs/img/scenario.png)

В строке **Pay** красным отмечены 12 неудачных попыток оплаты. [Как воспроизвести сбой](docs/demo.md#сбой-оплаты-и-восстановление)

## Локальный запуск

Нужны Git, make, Docker с Compose, 4 ГБ памяти и свободные порты `8090` и `8091`.

```bash
git clone https://github.com/Alexander-D-Karpov/canaryguard.git
cd canaryguard
make up
make demo
make smoke
```

Откройте [localhost:8090](http://localhost:8090/). Логин — `admin`. Пароль покажет `grep '^ADMIN_PASSWORD=' .env`.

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

[Архитектура](docs/architecture.md) · [API](docs/api.md) · [Python SDK](sdk/python/README.md) · [Checkout](docs/demo.md) · [Развёртывание](docs/deploy.md)

**[Участники](https://github.com/Alexander-D-Karpov/canaryguard/graphs/contributors)**

<p>
  <a href="https://github.com/Alexander-D-Karpov"><img src="https://avatars.githubusercontent.com/u/51019345?s=64" width="28" height="28" alt="Alexander-D-Karpov" title="Alexander-D-Karpov"></a>
  <a href="https://github.com/Vainslav"><img src="https://avatars.githubusercontent.com/u/139143272?s=64" width="28" height="28" alt="Vainslav" title="Vainslav"></a>
  <a href="https://github.com/AkkaRin11"><img src="https://avatars.githubusercontent.com/u/81064055?s=64" width="28" height="28" alt="AkkaRin11" title="AkkaRin11"></a>
  <a href="https://github.com/bogoyavlensciiAV"><img src="https://avatars.githubusercontent.com/u/167775424?s=64" width="28" height="28" alt="bogoyavlensciiAV" title="bogoyavlensciiAV"></a>
  <a href="https://github.com/MortuusHaron"><img src="https://avatars.githubusercontent.com/u/129862563?s=64" width="28" height="28" alt="MortuusHaron" title="MortuusHaron"></a>
  <a href="https://github.com/nikzarch"><img src="https://avatars.githubusercontent.com/u/153365178?s=64" width="28" height="28" alt="nikzarch" title="nikzarch"></a>
  <a href="https://github.com/Alexhappytim"><img src="https://avatars.githubusercontent.com/u/70791889?s=64" width="28" height="28" alt="Alexhappytim" title="Alexhappytim"></a>
  <a href="https://github.com/Sinchi1"><img src="https://avatars.githubusercontent.com/u/133340035?s=64" width="28" height="28" alt="Sinchi1" title="Sinchi1"></a>
</p>
