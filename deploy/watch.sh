#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

fingerprint() {
    {
        cksum Dockerfile go.mod go.sum
        find cmd config handler infra middleware pkg -type f -exec cksum {} +
    } | LC_ALL=C sort | cksum
}

seen=$(fingerprint)
printf '%s\n' 'Watching Sharp Agent Go sources.'
while sleep 2; do
    current=$(fingerprint)
    [ "$current" != "$seen" ] || continue
    seen=$current
    printf '%s\n' 'Go sources changed. Building the app image.'
    if docker compose build app && docker compose up -d --no-deps --wait --wait-timeout 120 app; then
        printf '%s\n' 'Sharp Agent Go API updated.'
    else
        printf '%s\n' 'Update failed. Waiting for the next source change.' >&2
    fi
done
