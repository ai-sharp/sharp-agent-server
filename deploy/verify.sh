#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
suffix=$$
hermes="sharp-test-hermes-$suffix"
redis="sharp-test-redis-$suffix"
network="sharp-test-network-$suffix"
inference="sharp-test-inference-$suffix"
gateway_key="sharp-verification-$suffix-$(date +%s)"
proof="sharp-file-proof-$suffix-$(date +%s)"
model="${SHARP_VERIFY_MODEL:-}"
state="$(mktemp -d)"
cleanup() {
    docker stop "$hermes" "$redis" "$inference" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    rm -f "$state/config.yaml" "$state/smoke.gguf"
    rmdir "$state"
}
trap cleanup EXIT
docker network create "$network" >/dev/null
docker run -d --rm --name "$redis" --network "$network" --network-alias redis \
    redis:8-alpine redis-server --save "" --appendonly no --maxmemory 16mb >/dev/null
if [ -n "$model" ]; then
    [ "$model" = qwen3.5:2b ] || exit 2
    model_file="${SHARP_VERIFY_GGUF:-$state/smoke.gguf}"
    if [ -z "${SHARP_VERIFY_GGUF:-}" ]; then
        url='https://huggingface.co/unsloth/Qwen3.5-2B-GGUF/resolve/802854bfd388ed92748de119df31327962811548/Qwen3.5-2B-Q4_K_M.gguf'
        if ! curl --fail --location --silent --show-error --connect-timeout 12 --max-time 240 -o "$model_file" "$url"; then
            curl --fail --location --silent --show-error --connect-timeout 12 --max-time 180 --continue-at - -o "$model_file" "$url"
        fi
        printf '%s  %s\n' aaf42c8b7c3cab2bf3d69c355048d4a0ee9973d48f16c731c0520ee914699223 "$model_file" | sha256sum -c -
        chmod 644 "$model_file"
    fi
    docker run -d --rm --name "$inference" --network "$network" --network-alias inference \
        -v "$(realpath "$model_file"):/models/smoke.gguf:ro" \
        ghcr.io/ggml-org/llama.cpp:server-b12949@sha256:df64ba4823d816624f4e14e6e79da6d1f876925905a7a4fb72a1ec868d5b5959 \
        --model /models/smoke.gguf --jinja \
        --alias "$model" --ctx-size 65536 --host 0.0.0.0 --port 8080 >/dev/null
    cat >"$state/config.yaml" <<EOF
model:
  provider: custom
  base_url: http://inference:8080/v1
  default: "$model"
  context_length: 65536
  api_key: local-test
terminal:
  backend: local
  cwd: /tmp
platform_toolsets:
  api_server:
    - terminal
    - file
EOF
else
    printf '{}\n' >"$state/config.yaml"
fi
chmod 644 "$state/config.yaml"
docker run -d --rm --name "$hermes" --network "$network" --network-alias hermes \
    -e API_SERVER_ENABLED=true -e API_SERVER_HOST=0.0.0.0 -e API_SERVER_KEY="$gateway_key" \
    -e HERMES_SKIP_CONFIG_MIGRATION=1 -v "$state/config.yaml:/opt/data/config.yaml:ro" \
    nousresearch/hermes-agent:v0.23.6 gateway run >/dev/null
ready=false
for _ in $(seq 1 36); do
    if docker exec "$hermes" python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8642/health',timeout=1)" >/dev/null 2>&1; then
        ready=true
        break
    fi
    if ! docker inspect "$hermes" >/dev/null 2>&1; then
        break
    fi
    sleep 2
done
if [ "$ready" != true ]; then
    docker logs --tail 25 "$hermes" || true
    printf '%s\n' 'Temporary Hermes did not reach readiness.' >&2
    exit 1
fi
if [ -n "$model" ]; then
    ready=false
    for _ in $(seq 1 60); do
        if docker exec "$hermes" python -c "import urllib.request; urllib.request.urlopen('http://inference:8080/health',timeout=1)" >/dev/null 2>&1; then
            ready=true
            break
        fi
        if ! docker inspect "$inference" >/dev/null 2>&1; then
            break
        fi
        sleep 3
    done
    if [ "$ready" != true ]; then
        docker logs --tail 25 "$inference" || true
        printf '%s\n' 'Temporary local model did not reach readiness.' >&2
        exit 1
    fi
    docker exec "$hermes" python -c 'from pathlib import Path; import sys; Path("/tmp/sharp-live-proof.txt").write_text(sys.argv[1])' "$proof"
fi
docker run --rm --network "$network" -v "$PWD:/src:ro" -w /src \
    -e SHARP_TEST_HERMES_ORIGIN=http://hermes:8642 -e SHARP_TEST_HERMES_KEY="$gateway_key" \
    -e SHARP_TEST_REDIS_URL=redis://redis:6379/0 \
    -e SHARP_TEST_MODEL="$model" -e SHARP_TEST_FILE_PROOF="$proof" \
    golang:1.27.4-alpine go test -count=1 -v ./tests/...
