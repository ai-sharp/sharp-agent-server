import json
import os
import secrets
import subprocess
from pathlib import Path

root = Path('/state/hermes')
spaces = json.loads(Path('/state/app/workspaces.json').read_text())
for index in range(2, 128):
    name = f'user-{index:03d}'
    home = root / 'profiles' / name
    home.mkdir(parents=True, exist_ok=True)
    env = home / '.env'
    if not env.exists():
        env.write_text('API_SERVER_KEY=' + secrets.token_hex(32) + '\n')
    key = next(line.split('=', 1)[1] for line in env.read_text().splitlines() if line.startswith('API_SERVER_KEY='))
    managed = Path('/state/tenant-providers') / name
    managed.mkdir(parents=True, exist_ok=True)
    os.chown(managed, 65532, 10000)
    os.chmod(managed, 0o2750)
    files = Path('/state/tenants') / name
    files.mkdir(exist_ok=True)
    os.chown(files, 65532, 65532)
    os.chmod(files, 0o750)
    os.chmod(env, 0o600)
    os.chown(home, 10000, 10000)
    os.chown(env, 10000, 10000)
    spaces.append(dict(id=name, title='Sharp Agent', hermes_origin=f'http://hermes:8642/p/{name}',
                       hermes_api_key=key, files_root=f'/tenants/{name}',
                       provider_config_root=f'/run/tenant-providers/{name}', open_registration=True))
spaces[1]['hermes_origin'] = 'http://hermes:8642/p/signup-1'
public = Path('/state/runner/users')
public.parent.chmod(0o755)
public.mkdir(exist_ok=True)
public.chmod(0o755)
for index, space in enumerate(spaces):
    name = space['id']
    home = root if index == 0 else Path('/state/signup-hermes') if index == 1 else root / 'profiles' / name
    key = home / 'workspace-ssh-key'
    if not key.exists():
        subprocess.run(['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-f', str(key)], check=True)
    os.chown(key, 10000, 10000)
    key.chmod(0o600)
    target = public / f'tenant{index}.pub'
    target.write_bytes(subprocess.check_output(['ssh-keygen', '-y', '-f', str(key)]))
    target.chmod(0o644)
    ssh = home / '.ssh'
    ssh.mkdir(exist_ok=True)
    known = ssh / 'known_hosts'
    known.write_bytes((root / '.ssh/known_hosts').read_bytes())
    os.chown(ssh, 10000, 10000)
    os.chown(known, 10000, 10000)
    files = Path('/state/workspace') if index == 0 else Path('/state/signup-workspace') if index == 1 else Path('/state/tenants') / name
    uid = 20000 + index
    subprocess.run(['setfacl', '-R', '-m', f'u:{uid}:rwX,u:65532:rwX', str(files)], check=True)
    subprocess.run(['setfacl', '-m', f'd:u:{uid}:rwx,d:u:65532:rwx,d:o::---', str(files)], check=True)
path = Path('/state/app/workspaces.json')
temp = path.with_suffix('.new')
temp.write_text(json.dumps(spaces))
os.chown(temp, 65532, 65532)
os.chmod(temp, 0o600)
temp.replace(path)
