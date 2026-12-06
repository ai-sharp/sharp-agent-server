#!/bin/sh
set -eu
cd "$(dirname "$0")"
runner="sharp-runner-check-$$"
network="sharp-runner-net-$$"
state="$(mktemp -d)"
cleanup() {
    docker stop "$runner" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    rm -f "$state/user-key" "$state/user-key.pub" "$state/known_hosts"
    rmdir "$state"
}
trap cleanup EXIT
ssh-keygen -q -t ed25519 -N '' -f "$state/user-key"
docker build -q -t sharp-agent-runner:verification ./runner
docker network create --internal "$network" >/dev/null
docker run -d --rm --name "$runner" --network "$network" --network-alias runner --read-only --init \
    --security-opt no-new-privileges --cap-drop ALL --cap-add SETUID --cap-add SETGID --cap-add SYS_CHROOT --cap-add AUDIT_WRITE --cap-add KILL \
    --memory 1g --pids-limit 64 --cpus 1.5 --tmpfs /run:mode=0755 --tmpfs /tmp --tmpfs /var/lib/sharp-sshd \
    --tmpfs /home/workspace:uid=65532,gid=65532,mode=0700 --tmpfs /workspace:uid=65532,gid=65532,mode=0700 \
    -v "$state/user-key.pub:/run/secrets/workspace-pubkey:ro" sharp-agent-runner:verification >/dev/null
for _ in $(seq 1 10); do
    if key="$(docker exec "$runner" cat /var/lib/sharp-sshd/ssh_host_ed25519_key.pub 2>/dev/null)"; then
        printf '[runner]:2222 %s\n' "$key" >"$state/known_hosts"
        break
    fi
    sleep 1
done
if [ ! -s "$state/known_hosts" ]; then
    docker logs "$runner" || true
    exit 1
fi
if ! docker run --rm --network "$network" --entrypoint /usr/bin/ssh \
    -v "$state/user-key:/tmp/user-key:ro" -v "$state/known_hosts:/tmp/known_hosts:ro" sharp-agent-runner:verification \
    -F /dev/null -i /tmp/user-key -o UserKnownHostsFile=/tmp/known_hosts -o StrictHostKeyChecking=yes -o BatchMode=yes \
    -p 2222 workspace@runner 'set -e; test "$(id -u)" = 65532; test -w /workspace; test ! -w /etc; test ! -e /var/run/docker.sock; test ! -e /opt/data; git --version'; then
    docker logs --tail 20 "$runner"
    exit 1
fi
