# Релизы CanaryGuard

Имена модулей имеют вид `go.akarpov.ru/canaryguard/<папка>`. Для разработки из общего репозитория Go использует `go.work`. В отдельных `go.mod` указаны версии `api` и `common`, которые можно установить без соседних каталогов.

## Установка v1.0.0

Внутри своего Go-модуля выполните нужную команду.

```bash
go get go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1@v1.0.0
go get go.akarpov.ru/canaryguard/common/id@v1.0.0
go install go.akarpov.ru/canaryguard/agent/cmd/cg-agent@v1.0.0
```

[Каталог модулей](https://go.akarpov.ru/canaryguard) указывает Go на репозиторий GitHub. Для скачивания архива с собственного зеркала достаточно задать `GOPROXY` для одной команды.

```bash
GOPROXY=https://go.akarpov.ru/proxy,https://proxy.golang.org,direct \
  go mod download -json go.akarpov.ru/canaryguard/api@v1.0.0
```

## Версии модулей

Тег `v1.0.0` обозначает выпуск платформы. В корне лежит рабочая область Go. Для каждого модуля есть тег подкаталога.

| Назначение | Теги |
| --- | --- |
| Контракты и библиотеки | `api/v1.0.0`, `common/v1.0.0` |
| Сервисы | `control/v1.0.0`, `scheduler/v1.0.0`, `telemetry/v1.0.0`, `history/v1.0.0`, `notifier/v1.0.0`, `agent/v1.0.0` |
| Утилиты | `load/v1.0.0`, `deploy/v1.0.0` |

`api/tools` используется только для генерации кода. Его зависимости отделены от публичного модуля `api`.

## Следующий выпуск

1. Проверьте изменения командой `make verify`. При изменениях нескольких сервисов также выполните `make e2e`.
2. При изменении контрактов выпустите новую версию `api`, обновите зависимости `common`, затем обновите сервисы. Для неопубликованных версий используйте локальную замену только в `go.work`.
3. Проверьте сборку из каждой папки без рабочей области. Для тестов хранилищ укажите переменные, которые выводит `make test-env`.
4. Установите теги изменённых модулей на проверенные коммиты. Опубликованные теги не перемещайте. Добавьте версии в `modules.yaml` репозитория [go-vanity](https://github.com/Alexander-D-Karpov/go-vanity) и пересоберите каталог.

```bash
for m in api common control scheduler telemetry history notifier agent load deploy; do
  (cd "$m" && export GOWORK=off && go mod tidy -diff && go test ./... && go build ./...) || exit 1
done
```

## SDK на Python

Версия SDK задаётся в `sdk/python/pyproject.toml` и `sdk/python/src/canaryguard/__init__.py`. Для локальной сборки дистрибутива используйте `python3 -m build sdk/python`.
