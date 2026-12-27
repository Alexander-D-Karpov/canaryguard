#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
ENV_FILE=${ENV_FILE:-.env}
compose() { docker compose --env-file "$ENV_FILE" -f deploy/compose.yaml "$@"; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
compose run --rm --no-deps -T tools cg-load tokens -n 200 >"$work/tokens.json"
key=$(compose run --rm --no-deps -T tools cg-stand load-key)
note="Server: $(nproc 2>/dev/null || echo '?') CPU, $(awk '/MemTotal/ {printf "%.0f GB", $2/1048576}' /proc/meminfo 2>/dev/null || echo 'memory unknown'), the client runs on the same machine."
code=0
compose run --rm --no-deps -T -e CG_KEY="$key" -v "$work:/work" tools \
    cg-load run -url http://web -tokens /work/tokens.json -report /work/report.md -note "$note" "$@" || code=$?
if [ -f "$work/report.md" ]; then
    mkdir -p docs
    cp "$work/report.md" docs/load-report.md
    cat docs/load-report.md
fi
exit "$code"
