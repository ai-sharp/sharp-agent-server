#!/bin/sh
set -eu
umask 077

app=/state/app
install -d -m 0700 "$app"

initialize_workspace() {
    hermes="$1"
    runner="$2"
    workspace="$3"
    providers="$4"
    install -d -m 0700 "$hermes" "$hermes/.ssh" "$runner"
    install -d -m 0750 -o 65532 -g 65532 "$workspace"
    chmod 0750 "$workspace"
    chown 65532:65532 "$workspace"
    install -d -m 2750 -o 65532 -g 10000 "$providers"
    chmod 2750 "$providers"
    if [ ! -s "$hermes/.env" ]; then
        temp="$(mktemp "$hermes/.dotenv.XXXXXX")"
        printf 'API_SERVER_KEY=%s\n' "$(openssl rand -hex 32)" >"$temp"
        mv -f "$temp" "$hermes/.env"
    fi

    if [ ! -s "$hermes/config.yaml" ]; then
        install -m 0600 /usr/local/share/sharp-agent/hermes.yaml "$hermes/config.yaml"
    fi
    if [ ! -s "$hermes/workspace-ssh-key" ]; then
        ssh-keygen -q -t ed25519 -N '' -f "$hermes/workspace-ssh-key"
    fi
    host_key="$runner/ssh_host_ed25519_key"
    if [ ! -s "$host_key" ]; then
        ssh-keygen -q -t ed25519 -N '' -f "$host_key"
    fi
    temp="$(mktemp "$runner/.workspace.XXXXXX")"
    ssh-keygen -y -f "$hermes/workspace-ssh-key" >"$temp"
    mv -f "$temp" "$runner/workspace.pub"
    temp="$(mktemp "$hermes/.ssh/.known-hosts.XXXXXX")"
    printf '[runner]:2222 %s\n' "$(ssh-keygen -y -f "$host_key")" >"$temp"
    mv -f "$temp" "$hermes/.ssh/known_hosts"
    chown -R 10000:10000 "$hermes/.ssh"
    chown 10000:10000 "$hermes" "$hermes/.env" "$hermes/config.yaml" "$hermes/workspace-ssh-key" "$hermes/workspace-ssh-key.pub"
    gateway_key="$(sed -n 's/^API_SERVER_KEY=//p' "$hermes/.env")"
    case "$gateway_key" in
        ''|*[!0-9a-f]*) printf '%s\n' 'Invalid stored Hermes gateway key.' >&2; exit 1 ;;
    esac
}

initialize_workspace /state/hermes /state/runner /state/workspace /state/providers
default_key="$gateway_key"
initialize_workspace /state/signup-hermes /state/signup-runner /state/signup-workspace /state/signup-providers
temp="$(mktemp "$app/.workspaces.XXXXXX")"
printf '[{"id":"default","title":"Sharp Agent","hermes_origin":"http://hermes:8642","hermes_api_key":"%s","files_root":"/workspace","provider_config_root":"/run/sharp-providers","open_registration":true},\n' "$default_key" >"$temp"
printf '{"id":"signup-1","title":"Sharp Agent","hermes_origin":"http://signup-hermes:8642","hermes_api_key":"%s","files_root":"/signup-workspace","provider_config_root":"/run/signup-providers","open_registration":true}]\n' "$gateway_key" >>"$temp"
chown 65532:65532 "$app" "$temp"
mv -f "$temp" "$app/workspaces.json"
install -d -m 0755 /state/tenants
python3 /usr/local/share/sharp-agent/profiles.py
printf '%s\n' 'Sharp Agent workspaces initialized. Sign in with email and password to register.'
