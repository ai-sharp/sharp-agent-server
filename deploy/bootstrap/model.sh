#!/bin/sh
set -eu

source='https://huggingface.co/ggml-org/Qwen3.5-0.8B-GGUF/resolve/1c0b5292de5ccd62235595d1557c0d70d46c3d9d'

verified() {
    [ -s "$1" ] && printf '%s  %s\n' "$digest" "$1" | sha256sum -c -s
}

download() {
    name="$1"
    digest="$2"
    file="/models/$name"
    partial="$file.part"
    if verified "$file"; then
        printf 'Using verified %s from the Docker volume.\n' "$name"
        return
    fi
    printf 'Downloading %s.\n' "$name"
    attempt=1
    while ! verified "$partial"; do
        if curl --fail --location --silent --show-error --proto '=https' --connect-timeout 20 --max-time 1800 \
            --continue-at - --output "$partial" "$source/$name"; then
            if verified "$partial"; then
                break
            fi
            rm -f "$partial"
            printf 'SHA-256 mismatch for %s.\n' "$name" >&2
        else
            case "$?" in
                22|33|36) rm -f "$partial" ;;
            esac
        fi
        if [ "$attempt" -ge 6 ]; then
            printf 'Could not download and verify %s.\n' "$name" >&2
            return 1
        fi
        attempt=$((attempt + 1))
        sleep 2
    done
    chmod 0644 "$partial"
    mv -f "$partial" "$file"
}

download Qwen3.5-0.8B-Q4_0.gguf 57d1997790d1744fba5b40a7317df71ea5e2acee28c47e78f0cce39c0703f8cf
download mmproj-Qwen3.5-0.8B-Q8_0.gguf 6c956be1be0cedf25f0c0452c0ec3d084608a5207ffca064f28ced88ace4d84d
