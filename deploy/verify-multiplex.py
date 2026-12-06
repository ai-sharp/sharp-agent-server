import concurrent.futures
import json
import sqlite3
import threading
import time
import urllib.error
import urllib.request
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

spaces = json.loads(Path('/run/sharp-bootstrap/workspaces.json').read_text())
spaces = [space for space in spaces if space['id'].startswith('user-')][-5:]
assert len(spaces) == 5
db = sqlite3.connect('file:/var/lib/sharp-agent/sharp-agent.sqlite?mode=ro', uri=True)
for space in spaces:
    assert not db.execute('SELECT 1 FROM app_users WHERE workspace_id=?', (space['id'],)).fetchone(), 'Test profile is occupied'
db.close()
seen = []
started = []
guard = threading.Lock()
expected = {space['id']: ('fixture-' + uuid.uuid4().hex, 'model-' + space['id']) for space in spaces}


class Model(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        match = [name for name, (key, model) in expected.items()
                 if self.headers.get('Authorization') == 'Bearer ' + key and body.get('model') == model]
        if len(match) != 1:
            self.send_error(403)
            return
        name = match[0]
        with guard:
            seen.append(name)
        self.send_response(200)
        streaming = body.get('stream', False)
        self.send_header('Content-Type', 'text/event-stream' if streaming else 'application/json')
        self.end_headers()
        if streaming:
            for delta, finish in [({'role': 'assistant', 'content': name}, None), ({}, 'stop')]:
                chunk = dict(id='fixture', object='chat.completion.chunk', model=body['model'],
                             choices=[dict(index=0, delta=delta, finish_reason=finish)])
                self.wfile.write(('data: ' + json.dumps(chunk) + '\n\n').encode())
            self.wfile.write(b'data: [DONE]\n\n')
        else:
            self.wfile.write(json.dumps(dict(id='fixture', object='chat.completion', model=body['model'],
                choices=[dict(index=0, message=dict(role='assistant', content=name), finish_reason='stop')],
                usage=dict(prompt_tokens=1, completion_tokens=1, total_tokens=2))).encode())


def request(space, path, body=None, key=None):
    headers = {'Authorization': 'Bearer ' + (key or space['hermes_api_key']), 'Content-Type': 'application/json'}
    if body is not None:
        headers['Idempotency-Key'] = str(uuid.uuid4())
    req = urllib.request.Request(space['hermes_origin'] + path, headers=headers,
                                 data=None if body is None else json.dumps(body).encode())
    with urllib.request.urlopen(req, timeout=30) as response:
        return json.load(response)


def run(space):
    name = space['id']
    other = next(candidate for candidate in spaces if candidate['id'] != name)
    try:
        request(space, '/v1/capabilities', key=other['hermes_api_key'])
    except urllib.error.HTTPError as error:
        assert error.code == 401
    else:
        raise AssertionError('Another profile key was accepted')
    result = request(space, '/v1/runs', dict(input='Reply with the requested identifier only. Do not use tools.',
        session_id='sharp-isolation-' + uuid.uuid4().hex, provider='custom:sharp-fixture', model=expected[name][1]))
    run_id = result['run_id']
    with guard:
        started.append((space, run_id))
    deadline = time.monotonic() + 90
    while time.monotonic() < deadline:
        result = request(space, '/v1/runs/' + run_id)
        if result['status'] in ('completed', 'failed', 'cancelled', 'incomplete'):
            assert result['status'] == 'completed' and name in result.get('output', ''), (name, result['status'], result.get('error'))
            try:
                request(other, '/v1/runs/' + run_id)
            except urllib.error.HTTPError as error:
                assert error.code == 404
            else:
                raise AssertionError('Another profile accessed the run')
            return
        time.sleep(0.25)
    raise AssertionError('Fixture run timed out')


server = ThreadingHTTPServer(('0.0.0.0', 18888), Model)
threading.Thread(target=server.serve_forever, daemon=True).start()
saved = {}
try:
    deadline = time.monotonic() + 180
    while True:
        try:
            for space in spaces:
                request(space, '/v1/capabilities')
            break
        except (urllib.error.URLError, TimeoutError):
            if time.monotonic() >= deadline:
                raise
            time.sleep(2)
    for space in spaces:
        file = Path(space['provider_config_root']) / 'config.yaml'
        saved[file] = file.read_bytes() if file.exists() else None
        key, model = expected[space['id']]
        file.write_text(json.dumps(dict(providers={'sharp-fixture': dict(name='Isolation fixture',
            api='http://sharp-multiplex-verification:18888/v1', api_key=key, transport='openai_chat', models={model: {}})})))
        file.chmod(0o640)
    with concurrent.futures.ThreadPoolExecutor(max_workers=5) as pool:
        list(pool.map(run, spaces))
    counts = {name: seen.count(name) for name in expected}
    assert set(seen) == set(expected) and len(seen) == 5, f'Missing or repeated model requests: {counts}'
    print('Verified 5 concurrent profiles, 5 separate keys/models, owner-only run access. Paid requests: 0.')
finally:
    for space, run_id in started:
        try:
            request(space, '/v1/runs/' + run_id + '/stop', {})
        except (urllib.error.URLError, TimeoutError):
            pass
    for file, content in saved.items():
        if content is None:
            file.unlink(missing_ok=True)
        else:
            file.write_bytes(content)
    server.shutdown()
