# Установка на сервер

Пример установки на Linux с работающим nginx и systemd для домена `canary.akarpov.ru`. По умолчанию интерфейс платформы доступен на `127.0.0.1:8090`. Nginx принимает HTTPS и проксирует запросы в контейнер `web`.

Нужны 2 ядра, 4 ГБ памяти и 20 ГБ диска. Диск считайте от потока: событие вместе с индексами занимает около 0,5 КБ и живёт 14 дней.

## Первый раз

1. Направьте DNS для `canary.akarpov.ru` на сервер. Проверьте доступность портов 80 и 443, наличие Docker Compose, Git, make, curl, nginx и Certbot. Пользователю нужен доступ к Docker. Для сертификата и настройки сайта скрипт использует `sudo`.

2. Клонируйте репозиторий и запустите платформу.

```bash
git clone https://github.com/Alexander-D-Karpov/canaryguard.git ~/canaryguard
cd ~/canaryguard
PUBLIC_URL=https://canary.akarpov.ru make up
```

`make up` создаст на сервере `.env` со случайными ключами и паролями. Оставьте локальный `.env` на своей машине.

На Docker 27 без Buildx сборка использует обычные слои Docker. Если сборка образа `tools` завершилась с ошибкой, файл `.env` ещё не создан. Исправьте ошибку сборки и повторите `make up`.

Если Docker сообщает, что порт занят, выберите свободные порты и измените `WEB_PORT` и `SHOP_PORT` в серверном `.env`. Например, для интерфейса подойдёт `WEB_PORT=28090`, для магазина — `SHOP_PORT=28091`. Затем повторите `PUBLIC_URL=https://canary.akarpov.ru make up`. Сценарии обращаются к магазину внутри сети Docker по адресу `http://shop:8000`.

3. Сохраните адрес в `.env` для последующих запусков. От него зависят ссылки в уведомлениях и признак `Secure` у cookie.

```bash
sed -i 's#^PUBLIC_URL=.*#PUBLIC_URL=https://canary.akarpov.ru#' .env
make smoke
```

4. Включите HTTPS. Скрипт читает `WEB_PORT` из переменных окружения или из строки `WEB_PORT=число` в серверном `.env`. По умолчанию используется порт 8090. Для прямого подключения скрипт откроет путь проверки домена, получит сертификат через Certbot и включит прокси. Понадобится работающий nginx с каталогом `sites-enabled` или `conf.d`. Скрипт остановится, если на месте нового сайта уже есть другая конфигурация.

```bash
sh deploy/https.sh
curl -fsS https://canary.akarpov.ru/healthz
```

Если DNS ведёт на внешний прокси, настройте на нём HTTPS до сервера приложения, проверку сертификата по имени `canary.akarpov.ru`, передачу `Host` и поддержку WebSocket. При `WEB_BIND=127.0.0.1` порт интерфейса остаётся доступен только на самом сервере.

Для отдельных сертификатов на прокси и сервере приложения настройте на прокси обработку HTTP-запросов к `/.well-known/acme-challenge/`. Сначала ищите файл в локальном каталоге Certbot. Если его нет, передавайте запрос по HTTP на сервер приложения с заголовком `Host: canary.akarpov.ru`. Остальные запросы перенаправляйте на HTTPS. После этого на сервере приложения подойдёт обычная команда `sh deploy/https.sh`.

Если на сервере приложения уже есть сертификат `*.akarpov.ru` с настроенным продлением, можно выбрать `sh deploy/https.sh --wildcard` при первой установке. Этот режим ищет сертификат в `/etc/nginx/ssl/akarpov-wildcard` или `/etc/letsencrypt/live/akarpov-wildcard`.

5. Откройте https://canary.akarpov.ru и войдите. Для тестового магазина выполните `make demo` и проверьте сценарий Checkout. Для новых сертификатов скрипт задаёт проверку и перезагрузку конфигурации nginx после продления. Если вы используете отдельные сертификаты, на каждом сервере проверьте продление командой `sudo certbot renew --cert-name canary.akarpov.ru --dry-run`.

Если страница запуска показывает **Connection lost**, проверьте передачу заголовков `Upgrade` и `Connection` в [конфигурации nginx](../deploy/nginx/host.conf).

## Настройки в `.env`

| Переменная | По умолчанию | Зачем |
| --- | --- | --- |
| `PUBLIC_URL` | `http://localhost:8090` | адрес интерфейса |
| `WEB_PORT`, `WEB_BIND` | `8090`, `127.0.0.1` | где слушать. Чтобы открыть без nginx, поставьте `WEB_BIND=0.0.0.0` |
| `SHOP_PORT` | `8091` | порт тестового магазина на `127.0.0.1` |
| `NET_PREFIX` | `10.213.90` | первые три октета свободной сети /24. Compose делит её на четыре подсети /26. Для e2e, отдельного агента и тестов по умолчанию используются `10.213.91`, `10.213.92` и `10.213.93` |
| `ADMIN_LOGIN`, `ADMIN_PASSWORD` | случайный пароль | вход. Поменяли здесь и выполнили `make up`: пароль сменился |
| `ALLOWED_IMAGES` | `canaryguard/*` | какие образы запускает агент этой машины |
| `AGENT_SLOTS` | `2` | сколько тестов он ведёт одновременно |
| `TELEGRAM_API_URL` | `https://api.telegram.org` | свой адрес, если Telegram с сервера недоступен |

После правки выполните `make up`.

## Обновление

```bash
git pull --ff-only && make up
```

Миграции базы применяются сами при старте. Пока сервис перезапускается, события ждут у агентов.

## Резервная копия

Сохраните дампы обеих баз в отдельном каталоге. Выполняйте команды в Bash.

```bash
cd ~/canaryguard
umask 077
backup=$(mktemp -d "$HOME/canaryguard-backup.XXXXXXXX")
compose=(docker compose --env-file .env -f deploy/compose.yaml)
"${compose[@]}" exec -T pg-control pg_dump -U postgres -Fc postgres > "$backup/control.dump"
"${compose[@]}" exec -T pg-telemetry pg_dump -U postgres -Fc postgres > "$backup/telemetry.dump"
printf '%s\n' "$backup"
```

Сохраните `.env` в защищённом хранилище отдельно от дампов. Без исходного `SEAL_KEY` сервисы не смогут расшифровать секреты. Для восстановления файлов тестов нужна отдельная резервная копия S3.

### Восстановление на чистой машине

Скопируйте исходный `.env` в корень нового клона с правами `0600`. Укажите в переменной `backup` путь к каталогу с дампами. Команды ниже заменяют содержимое целевых баз. Выполняйте их только в новой установке.

```bash
cd ~/canaryguard
compose=(docker compose --env-file .env -f deploy/compose.yaml)
"${compose[@]}" up -d --wait pg-control pg-telemetry
"${compose[@]}" exec -T pg-control pg_restore -U postgres -d postgres --exit-on-error --clean --if-exists < "$backup/control.dump"
"${compose[@]}" exec -T pg-telemetry pg_restore -U postgres -d postgres --exit-on-error --clean --if-exists < "$backup/telemetry.dump"
make up
make smoke
```

## Другое хранилище файлов

Подойдёт любое с API S3. В `deploy/compose.yaml` у `telemetry` поменяйте `S3_ENDPOINT`, `S3_ACCESS_KEY`, `S3_SECRET_KEY` и уберите сервис `s3`. Бакет `canaryguard` платформа создаст сама, если хватит прав.

## Диагностика

| Симптом | Куда смотреть |
| --- | --- |
| запуски висят в `Queued` | страница Agents: есть ли живой агент в нужном пуле. `make logs SERVICE=agent` |
| `Error`, «image cannot be pulled» | образа нет на машине агента и в реестре |
| `Error`, «is not allowed on this agent» | `ALLOWED_IMAGES` на этой машине |
| логов нет, а запуск прошёл | `make logs SERVICE=telemetry`: растёт ли очередь `queued` |
| уведомление не пришло | Alerts, таблица Sent messages: там ответ получателя |
| `queue is damaged` при старте | Сохраните копию тома. Проверьте состояние диска и указанный сегмент очереди. Удаление сегмента приведёт к потере его записей. |
