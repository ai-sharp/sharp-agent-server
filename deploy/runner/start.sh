#!/bin/sh
set -eu
umask 077
install -d -m 0755 /run/sshd
config=/etc/ssh/sharp_sshd_config
if [ "${SHARP_MULTITENANT:-}" = 1 ]; then
    config=/etc/ssh/sharp_multi_config
else
    install -m 0644 "${SHARP_RUNNER_PUBKEY_FILE:-/run/secrets/workspace-pubkey}" /run/sshd/workspace.pub
fi
if [ ! -s /var/lib/sharp-sshd/ssh_host_ed25519_key ]; then
    ssh-keygen -q -t ed25519 -N '' -f /var/lib/sharp-sshd/ssh_host_ed25519_key
fi
exec /usr/sbin/sshd -D -e -f "$config"
