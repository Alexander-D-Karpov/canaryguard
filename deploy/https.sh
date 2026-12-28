#!/bin/sh
set -eu
cd "$(dirname "$0")"
domain=canary.akarpov.ru
root=/var/www/canaryguard-acme
template=nginx/host.conf
site=/etc/nginx/sites-enabled/$domain
alternative=/etc/nginx/conf.d/$domain.conf
mode=${1:-direct}

fail() { echo "$*" >&2; exit 1; }
case "$mode" in
    direct|--wildcard) ;;
    *) fail "Usage: sh deploy/https.sh [--wildcard]" ;;
esac
port=${WEB_PORT:-}
if [ -z "$port" ] && [ -f ../.env ]; then
    port=$(sed -n 's/^WEB_PORT=//p' ../.env | tail -n 1)
fi
port=${port:-8090}
case "$port" in
    *[!0-9]*|0*|??????*) fail "Invalid WEB_PORT" ;;
esac
[ "$port" -le 65535 ] || fail "Invalid WEB_PORT"
upstream=127.0.0.1:$port

# Пока nginx перечитывает конфигурацию, другой сайт может ответить двоичными данными.
healthy() {
    curl -fsS --noproxy '*' --max-time 10 "$@" >"$response" &&
        printf 'ok\n' | cmp -s - "$response"
}

check_nginx() {
    result=$(sudo nginx -t 2>&1) || { echo "$result" >&2; return 1; }
    if echo "$result" | grep -F 'conflicting server name' | grep -Fq "$domain"; then
        echo "Another nginx site already serves $domain" >&2
        return 1
    fi
}

check_http() {
    redirect=$(curl -sS --noproxy '*' --max-time 5 --resolve "$domain:80:127.0.0.1" \
        -o /dev/null -w '%{http_code} %{redirect_url}' "http://$domain/healthz") || return 1
    [ "$redirect" = "301 https://$domain/healthz" ]
}

check_https() {
    healthy --resolve "$domain:443:127.0.0.1" "https://$domain/healthz"
}

# После reload старые обработчики могут ещё отвечать на запросы.
wait_for() {
    attempts=10
    until "$1"; do
        attempts=$((attempts - 1))
        [ "$attempts" -gt 0 ] || return 1
        sleep 1
    done
}

work=$(mktemp -d)
http=$work/http
full=$work/full
response=$work/response
trap 'rm -f -- "$http" "$full" "$response"; rmdir "$work"' EXIT
healthy "http://$upstream/healthz" || fail "Start CanaryGuard on $upstream first"
curl -fsS --noproxy '*' --max-time 5 "http://$upstream/" | grep -Fq '<title>CanaryGuard</title>' ||
    fail "Expected CanaryGuard on $upstream"
if [ -e "$alternative" ] || [ -L "$alternative" ] || [ ! -d /etc/nginx/sites-enabled ]; then
    [ ! -e "$site" ] && [ ! -L "$site" ] || fail "Two nginx sites found for $domain"
    [ -d /etc/nginx/conf.d ] || fail "No nginx site directory found"
    site=$alternative
fi

# Первый блок обслуживает проверку домена и не требует сертификата.
sed -n '1,/^}/p' "$template" >"$http"
previous=
created=no
finished=no
cleanup() {
    if [ "$finished" = no ]; then
        if [ "$created" = yes ]; then
            sudo rm -f -- "$site"
        elif [ "$previous" = http ]; then
            sudo install -m 0644 "$http" "$site"
        fi
        if [ "$created" = yes ] || [ "$previous" = http ]; then
            check_nginx && sudo systemctl reload nginx
        fi
    fi
    rm -f -- "$http" "$full" "$response"
    rmdir "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

check_nginx || exit 1
cert_dir=/etc/letsencrypt/live/$domain
if [ "$mode" = --wildcard ]; then
    # Когда DNS ведёт на внешний прокси, HTTP-01 не попадает на этот сервер.
    for cert in /etc/nginx/ssl/akarpov-wildcard /etc/letsencrypt/live/akarpov-wildcard; do
        if sudo test -s "$cert/fullchain.pem" && sudo test -s "$cert/privkey.pem"; then
            cert_dir=$cert
            break
        fi
    done
    [ "$cert_dir" != "/etc/letsencrypt/live/$domain" ] || fail "No existing wildcard certificate found on the origin"
fi
sed -e "s|/etc/letsencrypt/live/$domain/|$cert_dir/|g" \
    -e "s|127[.]0[.]0[.]1:8090;|$upstream;|g" "$template" >"$full"
if [ -e "$site" ] || [ -L "$site" ]; then
    if cmp -s "$full" "$site"; then
        previous=full
    elif [ ! -L "$site" ] && cmp -s "$http" "$site"; then
        previous=http
    else
        fail "Existing site differs from CanaryGuard, leaving it untouched"
    fi
else
    sudo install -m 0644 "$http" "$site"
    created=yes
    check_nginx || exit 1
    sudo systemctl reload nginx
fi

wait_for check_http || fail "nginx did not load the HTTP site"
if [ "$mode" = direct ] && ! sudo test -s "/etc/letsencrypt/live/$domain/fullchain.pem"; then
    sudo mkdir -p "$root"
    sudo certbot certonly --webroot -w "$root" --cert-name "$domain" -d "$domain" \
        --deploy-hook 'nginx -t -q && systemctl reload nginx'
fi
if [ "$previous" != full ]; then
    sudo install -m 0644 "$full" "$site"
fi
check_nginx || exit 1
sudo systemctl reload nginx
wait_for check_https || fail "HTTPS health check failed"
finished=yes
echo "HTTPS ready at https://$domain"
