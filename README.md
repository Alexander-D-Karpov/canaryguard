<div align="center">

<img src="web/public/favicon.svg" width="72" alt="">

# CanaryGuard

Проверки пользовательских сценариев по расписанию.<br>
История запусков, логи в реальном времени и уведомления о сбоях.

[Запуск](#запуск) | [Архитектура](#архитектура) | [Модули](#модули) | [Свой тест](#свой-тест) | [Проверки](#проверки) | [Документация](#документация)

</div>

![Время ответа и результаты отдельных шагов за последний час](docs/img/scenario.png)

CanaryGuard запускает тесты в Docker и показывает результат каждого шага. Например, сценарий Checkout раз в минуту входит в тестовый магазин, ищет товар, добавляет его в корзину и оплачивает заказ. Если платёжный сервис вернёт 502, в истории будет виден сбой на шаге `Pay` вместе с логом запроса.

- Запускайте контейнеры вручную или по cron. Для каждого сценария можно задать лимиты CPU, памяти, числа процессов, времени выполнения и тишины.
- Подключайте агентов из других сетей, в том числе из-за NAT. При обрыве связи агент сохраняет события и файлы на диске.
- Смотрите доступность, p50, p95 и p99 по сценарию и отдельным шагам за час, сутки, 7 или 30 дней.
- Настройте Telegram, Slack или webhook. Укажите, сколько последовательных сбоев считать инцидентом. После восстановления придёт отдельное сообщение.

## Запуск

Понадобятся Docker с плагином Compose, Git, make, 4 ГБ памяти и свободные порты 8090 и 8091. Выполните команды в терминале.

```bash
git clone https://github.com/Alexander-D-Karpov/canaryguard.git
cd canaryguard
make up
make demo
make smoke
```

`make up` собирает образы и при первом запуске создаёт `.env`. Команда `make demo` добавляет тестовый магазин и сценарии. Проверка `make smoke` создаёт временный проект, ждёт запуска по расписанию и сверяет итог, семь шагов и лог.

Откройте [CanaryGuard](http://localhost:8090) и войдите под именем `admin`. Чтобы посмотреть пароль в своём терминале, выполните команду из корня репозитория.

```bash
grep '^ADMIN_PASSWORD=' .env
```

В проекте **Demo** выберите **Checkout**. После ближайшего запуска откройте строку со статусом **Passed**. В сценарии с авторизацией восемь шагов, включая **Log in**. Инструкции по проверке сбоя оплаты и уведомлений есть в [руководстве по Checkout](docs/demo.md).

Интерфейс и [документация API](http://localhost:8090/docs/) по умолчанию доступны только с этой машины. Для внешнего доступа используйте [nginx и HTTPS](docs/deploy.md).

| Команда | Действие |
| --- | --- |
| `make logs SERVICE=agent` | Показать последние сообщения агента и следить за новыми |
| `make browser` | Добавить сценарий покупки в Chromium |
| `make down` | Остановить платформу с сохранением данных |
| `make` | Показать список команд |

## Архитектура

```mermaid
flowchart TB
  user([Браузер, CI]) --> web[web: nginx и интерфейс]
  subgraph server[Сервер]
    web --> control & scheduler & notifier & telemetry & history
    control & scheduler & notifier --- pgc[(PostgreSQL: управление)]
    telemetry --> s3[(S3: файлы)]
    telemetry -->|события| history
    history --- pgt[(PostgreSQL: события)]
    notifier --> out([Telegram, Slack, webhook])
  end
  subgraph node[Машина с Docker]
    agent -->|задания, события, файлы| web
    test[контейнер с тестом] -->|шаги, логи, файлы| agent
  end
```

Планировщик ставит запуск в очередь. Свободный агент получает задание, запускает контейнер с заданными лимитами и продлевает аренду, пока идёт тест. Результаты шагов, логи и файлы появляются в интерфейсе по мере поступления.

События и данные управления хранятся в отдельных базах PostgreSQL. После завершения контейнера планировщик записывает результат. Сервисы истории и уведомлений читают журнал результатов независимо друг от друга.

[Описание архитектуры](docs/architecture.md) содержит схему данных, правила расчёта доступности и порядок восстановления после сбоя.

## Модули

| Модуль | Назначение | Технологии |
| --- | --- | --- |
| [control](control/README.md) | Вход, API-ключи, проекты, сценарии, секреты | Go, PostgreSQL |
| [scheduler](scheduler/README.md) | Расписания, очередь, аренда и статусы запусков | Go, PostgreSQL |
| [agent](agent/README.md) | Запуск контейнеров, лимиты, таймауты и отправка событий | Go, Docker Engine API |
| [telemetry](telemetry/README.md) | Приём событий и файлов | Go, очередь на диске, S3 |
| [history](history/README.md) | История, поток событий и метрики | Go, PostgreSQL |
| [notifier](notifier/README.md) | Инциденты и доставка уведомлений | Go, PostgreSQL |
| [load](load/README.md) | Нагрузочное тестирование и сверка событий | Go |
| [web](web/README.md) | Веб-интерфейс | React, TypeScript, Vite |
| [sdk](sdk/README.md) | Библиотека Python, примеры тестов и тестовый магазин | Python, Playwright |
| [api](api/README.md) | Контракты и генерация клиентов | Protobuf, Connect, OpenAPI |
| [common](common/README.md) | Авторизация, очереди и работа с базой | Go |
| [deploy](deploy/README.md) | Сборка образов, сети, прокси и сквозные проверки | Docker Compose, nginx |

## Свой тест

Контейнер сообщает об успехе кодом завершения 0. Агент собирает stdout и stderr. Для отдельных шагов и файлов используйте [SDK для Python](sdk/python/README.md) или [HTTP API](docs/api.md).

```python
import os
from urllib.request import urlopen

from canaryguard import scenario, step


@scenario("Shop health")
def check():
    with step("Open health endpoint"):
        url = os.environ["TARGET_URL"].rstrip("/") + "/healthz"
        with urlopen(url, timeout=5) as response:
            if response.status != 200:
                raise RuntimeError(f"Unexpected status {response.status}")


if __name__ == "__main__":
    check.run()
```

В **Overview → New scenario** укажите образ, переменные окружения и расписание. В сети тестового магазина используйте `TARGET_URL=http://shop:8000`. Готовый пример включает [код покупки](sdk/canaries/http/canary.py) и [Dockerfile](sdk/canaries/http/Dockerfile).

По умолчанию Compose разрешает агенту запускать образы `canaryguard/*`. Для своего реестра добавьте в `.env` строку вида `ALLOWED_IMAGES=canaryguard/*,registry.example.com/shop/*` и повторите `make up`.

## Агент на другой машине

1. В **Settings → API keys** создайте ключ с пресетом **Agent** и пулом `fog`.
2. На машине с Docker скачайте репозиторий. Из корня проекта выполните `cp deploy/agent.env.example .env.agent` и `chmod 600 .env.agent`.
3. Укажите в `.env.agent` адрес платформы, ключ и уникальное имя агента. Запустите Compose.

```bash
docker compose --env-file .env.agent -f deploy/compose.agent.yaml up -d --build
```

Проверьте статус **Online** на странице **Agents**. Чтобы направить тест на эту машину, выберите пул `fog` в его расписании.

## Проверки

| Команда | Что проверяет |
| --- | --- |
| `make smoke` | Запуск по расписанию, контейнер, поток событий и итог на работающей платформе |
| `make e2e` | 14 проверок на отдельном стенде, включая отключение сети, остановку агента и сбои хранилища |
| `make setup`, затем `make verify` | Форматирование, статический анализ, типы, тесты сервисов, SDK и интерфейса |
| `make load` | Приём 2000 событий в секунду от 200 канареек в течение 10 минут и сверку с историей |

Для проверки исходного кода нужны Docker, Go 1.27, gcc, Node.js 24 и Python 3.11 или новее. [Инструкция по тестированию](docs/testing.md) описывает запуск отдельных проверок и подготовку базы и S3.

## Документация

- [Архитектура и статусы запусков](docs/architecture.md)
- [API, авторизация и примеры запросов](docs/api.md)
- [Установка на сервер, HTTPS и резервное копирование](docs/deploy.md)
- [Checkout и диагностика сбоев](docs/demo.md)
- [Проверка кода и интеграционные тесты](docs/testing.md)
- [Нагрузочный тест и результаты измерений](docs/load.md)
- [Ограничения платформы](docs/limits.md)
- [Публикация модулей Go и SDK](docs/release.md)
