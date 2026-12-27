#!/bin/sh
# ROLES содержит пары «имя:пароль» через пробел. Скрипт выполняется только для пустой базы.
set -eu
for pair in $ROLES; do
    name=${pair%%:*}
    password=${pair#*:}
    psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v name="$name" -v password="$password" <<'SQL'
CREATE ROLE :"name" LOGIN PASSWORD :'password' CONNECTION LIMIT 60;
CREATE SCHEMA :"name" AUTHORIZATION :"name";
SQL
done
psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c 'REVOKE ALL ON SCHEMA public FROM PUBLIC'
