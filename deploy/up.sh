#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

ENV_FILE=${ENV_FILE:-.env}
compose() { docker compose --env-file "$ENV_FILE" -f deploy/compose.yaml "$@"; }

docker compose version >/dev/null 2>&1 || { echo "Docker with the compose plugin is needed: https://docs.docker.com/engine/install/" >&2; exit 1; }

# Без Buildx старые версии Compose могут запустить несколько сборок Go одновременно.
if [ -z "${DOCKER_BUILDKIT:-}" ] && ! docker buildx version >/dev/null 2>&1; then
    export DOCKER_BUILDKIT=0 COMPOSE_PARALLEL_LIMIT="${COMPOSE_PARALLEL_LIMIT:-1}"
fi

echo "Building images, the first time takes a few minutes"
tools_image="canaryguard/tools:${CG_IMAGE_TAG:-local}"
if [ -f "$ENV_FILE" ]; then
    tools_image=$(compose config --images tools)
fi
docker build -q -t "$tools_image" --target tools -f deploy/Dockerfile . >/dev/null

if [ ! -f "$ENV_FILE" ]; then
    (umask 077 && docker run --rm "$tools_image" cg-keys >"$ENV_FILE.new" && mv "$ENV_FILE.new" "$ENV_FILE")
    echo "Wrote new keys and passwords to $ENV_FILE"
fi

# Образы локальных тестов должны быть готовы до запуска агента.
compose --profile canaries build
compose up -d --wait --wait-timeout 180 web control scheduler telemetry history notifier shop

# Если старый ключ ещё действует, cg-stand возвращает пустую строку.
key=$(compose run --rm --no-deps -T tools cg-stand agent-key)
if [ -n "$key" ]; then
    (umask 077 && { grep -v '^AGENT_KEY=' "$ENV_FILE" || true; echo "AGENT_KEY=$key"; } >"$ENV_FILE.new" && mv "$ENV_FILE.new" "$ENV_FILE")
fi

compose up -d --wait --wait-timeout 60 agent

value() { sed -n "s/^$1=//p" "$ENV_FILE" | tail -1; }
url=${PUBLIC_URL:-$(value PUBLIC_URL)}
echo
echo "CanaryGuard is running: $url"
echo "Login:    $(value ADMIN_LOGIN)"
echo "Password: see ADMIN_PASSWORD in $ENV_FILE"
echo "API docs: $url/docs/"
echo "Next:     make demo"
