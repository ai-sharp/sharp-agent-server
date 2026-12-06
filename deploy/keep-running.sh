#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mkdir -p .agentai/logs
exec >>.agentai/logs/server.log 2>&1
if ! sh deploy/start.sh "$@"; then
    printf '%s\n' 'Startup check failed. Keeping WSL active for diagnostics while containers are running.'
fi
while [ -n "$(docker compose ps --status running -q)" ]; do
    sleep 10
done
