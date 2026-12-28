#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
export COMPOSE_PROJECT_NAME=canaryguard-e2e RUN_NETWORK=canaryguard-e2e-runs NET_PREFIX=10.213.91
export WEB_PORT="${WEB_PORT:-18090}" SHOP_PORT="${SHOP_PORT:-18091}" AGENT_SLOTS=8 ALLOW_PRIVATE_TARGETS=true
export ENV_FILE=.env.e2e COMPOSE_PROGRESS=quiet CG_IMAGE_TAG=e2e
compose() { docker compose --env-file "$ENV_FILE" -f deploy/compose.yaml "$@"; }
finish() {
    code=$?
    if [ "$code" -ne 0 ]; then
        compose logs --no-color >e2e.log 2>&1 || true
        echo "Service logs are in e2e.log" >&2
    fi
    if [ -z "${KEEP:-}" ]; then
        compose --profile '*' down -v >/dev/null 2>&1 || true
        rm -f "$ENV_FILE"
    fi
}
trap finish EXIT
sh deploy/up.sh >/dev/null
compose run --rm --no-deps -T --use-aliases tools cg-stand e2e -only "${1:-}"
