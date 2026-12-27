# api

Контракты всей платформы. Из этих файлов собирается код для Go и TypeScript и описание OpenAPI, руками запросы никто не пишет.

| Папка | Что в ней |
| --- | --- |
| `proto/canaryguard/v1` | источник правды: сервисы, сообщения, права |
| `gen/go` | код для Go |
| `gen/openapi/canaryguard.yaml` | OpenAPI 3.0, на платформе его показывает `/docs/` |
| `../web/src/gen` | код для TypeScript |
| `openapi.base.yaml`, `openapi.files.yaml` | то, чего нет в proto: вход и адреса `/files/` |
| `tools` | версии генераторов и правка OpenAPI до версии 3.0 |

## Что описано

| Файл | Сервисы | Кто отвечает |
| --- | --- | --- |
| `auth.proto` | `AuthService`, `KeyService` | [control](../control/README.md) |
| `control.proto` | `ProjectService`, `ScenarioService`, `SecretService` | [control](../control/README.md) |
| `scheduler.proto` | `ScheduleService`, `RunService`, `AgentService` | [scheduler](../scheduler/README.md) |
| `telemetry.proto` | `TelemetryService`, все события теста | [telemetry](../telemetry/README.md) |
| `history.proto` | `HistoryService` | [history](../history/README.md) |
| `notifier.proto` | `ChannelService` | [notifier](../notifier/README.md) |
| `options.proto` | опция `scope`: какое право нужно методу | [common/auth](../common/README.md) |

```proto
rpc ListRuns(ListRunsRequest) returns (ListRunsResponse) {
  option (scope) = "runs:read";
}
```

Право написано рядом с методом, проверяет его общий код. Метод без права сервис не примет.

## Поменять контракт

1. Правка в `proto`.
2. `make gen`.
3. Правки во всех, кто этим пользуется, тем же коммитом. CI проверит, что собранный код не отстал от proto.

Поля не переименовываем и номера не занимаем заново: старый агент должен понимать новую платформу.

## Технологии

Protobuf, buf 1.76 (проверка и сборка), Connect 2: один обработчик понимает gRPC, обычный POST с JSON и WebSocket. Как вызывать: [docs/api.md](../docs/api.md).
