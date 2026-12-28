# canaryguard для Python

SDK передаёт шаги, этапы, логи и файлы сценария в CanaryGuard. Для работы нужен Python 3.11 или новее. Сторонних зависимостей нет.

## Первый сценарий

Из корня репозитория запустите тестовый магазин и установите библиотеку в виртуальное окружение.

```bash
make up
python3 -m venv .venv
.venv/bin/python -m pip install -e ./sdk/python
```

Сохраните пример в `check_shop.py`. Он проверяет поиск товара и прикладывает ответ магазина к шагу.

```python
import json
import os
from urllib.request import urlopen

from canaryguard import attach, log, milestone, scenario, step


@step("Search product")
def search():
    shop = os.getenv("TARGET_URL", "http://localhost:8091").rstrip("/")
    with urlopen(shop + "/api/products?q=lamp", timeout=5) as response:
        data = response.read()
        log.info("GET /api/products %s", response.status)
    attach("products.json", data)
    if not json.loads(data)["products"]:
        raise AssertionError("No lamps found")


@scenario("Catalog")
def catalog():
    with milestone("Storefront"):
        search()


if __name__ == "__main__":
    catalog.run()
```

Выполните `.venv/bin/python check_shop.py`. При успешной проверке процесс завершится с кодом 0. В консоли будут видны этап Storefront, шаг Search product и строка с кодом ответа.

При запуске в контейнере укажите `TARGET_URL=http://shop:8000`. Агент передаст контейнеру `CANARY_TELEMETRY_URL` и `CANARY_TOKEN`. SDK использует их для отправки событий и файлов на платформу.

## API библиотеки

| Вызов | Назначение |
|---|---|
| `scenario(name)` | весь тест. `.run()` выполняет его и выходит с кодом 0 или 1 |
| `milestone(name)` | этап: несколько шагов с общим смыслом |
| `step(name)` | шаг: одно действие с проверкой |
| `log.info(text, *args)` | строка лога. Ещё есть `debug`, `warning`, `error`, `exception` |
| `attach(path)`, `attach(name, data)` | файл до 20 МБ, не больше 50 на запуск |
| `heartbeat()` | «я жив» для долгого шага, который ничего не пишет |
| `LogHandler()` | направляет обычный `logging` в лог запуска |

`scenario`, `milestone` и `step` работают и декоратором, и блоком `with`, с обычными и `async` функциями, из любого потока.

## Поведение при выполнении

- Шаг упал, если из него вылетело исключение. В список шагов попадает первая строка ошибки, стек уходит в лог.
- Шаг с тем же именем в том же этапе получает имя `Pay #2`.
- Телеметрия не роняет и не задерживает тест. Нет связи: события копятся в памяти, до 8 МБ. Кончилось место: первыми пропадают логи, и в журнале остаётся строка о том, сколько их было. Шаги сохраняются.
- На выход тратит не больше 9 секунд. По SIGTERM успевает выполнить `finally` и отправить накопленное.
- `heartbeat()` сам не вызывается: зависший тест выглядел бы живым.

## Без SDK

SDK не обязателен. Шаг это один запрос:

```bash
curl "$CANARY_TELEMETRY_URL/canaryguard.v1.TelemetryService/Ingest" \
  -H "Authorization: Bearer $CANARY_TOKEN" -H "Content-Type: application/json" \
  -d '{"events":[{"step_pass":{"step":"Log in","duration_ms":184}}]}'

curl -T shot.png "$CANARY_TELEMETRY_URL/files/shot.png?step=Log%20in" -H "Authorization: Bearer $CANARY_TOKEN"
```

```js
// Node 18 и новее
const send = (...events) =>
  fetch(`${process.env.CANARY_TELEMETRY_URL}/canaryguard.v1.TelemetryService/Ingest`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${process.env.CANARY_TOKEN}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ events }),
  })

await send({ step_start: { step: 'Log in' } })
await send({ step_fail: { step: 'Log in', error: 'expected 200, got 502' } })
```

Тест, который вообще ничего не знает о платформе, тоже годится: итог берётся из кода завершения, а stdout и stderr попадают в лог.

Поля событий описаны в `api/proto/canaryguard/v1/telemetry.proto` и на странице `/docs/` платформы.

## Разработка

```bash
pip install -e '.[dev]'
pytest && ruff check . && mypy --strict src
```
