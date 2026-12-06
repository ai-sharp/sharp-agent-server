#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

if [ "$#" -gt 1 ]; then
    printf '%s\n' 'Usage: sh deploy/start.sh [public-hostname-or-IPv4]' >&2
    exit 2
fi

host="${1:-${SHARP_PUBLIC_HOST:-}}"
set --
if [ -n "$host" ]; then
    case "$host" in
        *[!A-Za-z0-9.-]*) printf '%s\n' 'Enter a hostname or IPv4 address without a scheme, port or path.' >&2; exit 2 ;;
    esac
    export SHARP_PUBLIC_HOST="$host"
    url="https://$host/api/v1"
    set -- --profile public
fi

docker compose "$@" up -d --build --wait --wait-timeout 3600
if [ -z "$host" ]; then
    address="$(docker compose port app 8080)"
    url="http://localhost:${address##*:}/api/v1"
fi
printf '\nSharp Agent Desktop URL: %s\n' "$url"
printf '%s\n' 'Sign in with email and password to register a new account.'
