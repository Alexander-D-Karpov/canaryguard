# API

Контракты в `api/proto/canaryguard/v1` служат источником для генерации клиентского кода и документации.

- `api/gen/openapi/canaryguard.yaml`, OpenAPI 3.0. На работающей платформе его показывает Swagger UI по адресу `/docs/`.
- код для Go в `api/gen/go` и для TypeScript в `web/src/gen`.

После изменения proto выполните `make gen`.

## Как вызвать

Для одиночного вызова используйте `POST /canaryguard.v1.<Сервис>/<Метод>` с телом JSON. Имена полей соответствуют proto. Пример ниже рассчитан на Bash. Для доступа создайте API-ключ в **Settings → API keys** и передайте его через переменную `CG_KEY`.

```bash
CG=http://localhost:8090

call() {
  printf 'Authorization: Bearer %s\n' "$CG_KEY" |
    curl -sS "$CG/canaryguard.v1.$1" -H @- -H 'Content-Type: application/json' -d "$2"
}

call ProjectService/ListProjects '{}'
call RunService/ListRuns '{"project_id":"<id>","page_size":5}'
call RunService/StartRun '{"scenario_id":"<id>","pool":"cloud","request_id":"release-42"}'
```

`request_id` делает запуск из CI безопасным: повтор с той же строкой вернёт тот же запуск.

Для следующего примера создайте в проекте секрет `SHOP_PASSWORD`. Подставьте идентификатор проекта при создании сценария, а полученный идентификатор сценария используйте для расписания с интервалом в пять минут.

```bash
call ScenarioService/CreateScenario '{
  "project_id": "<id>", "name": "Checkout",
  "spec": {
    "image": "canaryguard/canary-http:local",
    "env": {"TARGET_URL": "http://shop:8000", "SHOP_PASSWORD": "${secret:SHOP_PASSWORD}"},
    "limits": {"cpu_millis": 500, "memory_mb": 128, "pids": 32},
    "timeout": "60s", "silence_timeout": "30s"
  }}'
call ScheduleService/CreateSchedule '{"scenario_id":"<id>","cron":"*/5 * * * *","timezone":"Europe/Moscow","pool":"cloud"}'
```

## Кто может вызывать

| Кто | Чем представляется | Что может |
| --- | --- | --- |
| человек | cookie после `AuthService/Login` | всё, кроме работы агента и приёма событий |
| программа | API-ключ `cg_...` | то, что отмечено при создании: права, проекты, пулы, срок |
| тест | токен запуска | присылать события и файлы своего запуска |

Право, нужное методу, написано рядом с ним в proto, в опции `scope`, и в описании на `/docs/`. Чужой проект выглядит как несуществующий.

## Ошибки

```json
{"code": "invalid_argument", "message": "timeout is 1s, want 5s to 30m0s"}
```

| HTTP | `code` | Что делать |
| --- | --- | --- |
| 400 | `invalid_argument` | исправить запрос, повторять в том же виде бесполезно |
| 401 | `unauthenticated` | нет ключа, он отозван или кончился |
| 403 | `permission_denied` | у ключа нет этого права |
| 404 | `not_found` | нет такого объекта или он в чужом проекте |
| 409 | `already_exists` | имя занято |
| 429 | `resource_exhausted` | подождать и повторить |
| 503 | `unavailable` | подождать и повторить |

## Приём событий

`TelemetryService/Ingest` принимает до 500 событий и 1 МБ. Тот же адрес есть у агента, поэтому тесту всё равно, есть ли сейчас связь с платформой. Примеры на curl, Node и Python: [sdk/python/README.md](../sdk/python/README.md).

Файлы: `PUT /files/<имя>?step=<шаг>`, до 20 МБ, не больше 50 файлов и 100 МБ на запуск. Заголовок `Idempotency-Key` делает повтор безопасным. Скачать: `GET /files/<проект>/<запуск>/<файл>`, ссылки отдаёт `HistoryService/ListFiles`.

## Живой поток

`HistoryService/WatchRun` отдаёт события запуска по мере появления. Это двусторонний метод: в браузере он идёт по WebSocket, обычным POST его не вызвать.

```ts
import { createClient } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'

const history = createClient(HistoryService, createConnectTransport({ baseUrl: location.origin }))

let after = 0n
for await (const { update } of history.watchRun((async function* () { yield { runId, after } })())) {
  if (update.case === 'event') after = update.value.position // с неё продолжаем после обрыва
  if (update.case === 'finished') console.log(update.value.status)
}
```

Сначала приходит прошлое, потом новое, теми же сообщениями. После итога поток не закрывается: с узла, где пропадала связь, события могут прийти позже. Итог тоже может смениться, верен тот, у которого больше `revision`.

На Go то же самое: `deploy/internal/stand/client.go`, метод `Watch`.
