#!/bin/sh
set -eu



verified() {
    [ -s "$1" ] && printf '%s  %s\n' "$digest" "$1" | sha256sum -c -s
}

download() {
    name="$1"
    digest="$2"
    url="$3"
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
            --continue-at - --output "$partial" "$url"; then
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

download Qwen3.5-2B-Q4_K_M.gguf aaf42c8b7c3cab2bf3d69c355048d4a0ee9973d48f16c731c0520ee914699223 'https://huggingface.co/unsloth/Qwen3.5-2B-GGUF/resolve/802854bfd388ed92748de119df31327962811548/Qwen3.5-2B-Q4_K_M.gguf'
download mmproj-Qwen3.5-2B-BF16.gguf f17196c0d8fc756bc65be60075bd4a359917eee8a438505639511727c585d3c2 'https://huggingface.co/unsloth/Qwen3.5-2B-GGUF/resolve/5d6d00d4a1799638a6a3e338739833dfe807a03f/mmproj-BF16.gguf'
