from pathlib import Path

managed = Path('/opt/hermes/hermes_cli/managed_scope.py')
source = managed.read_text()
needle = '    override = os.environ.get("HERMES_MANAGED_DIR", "").strip()'
assert source.count(needle) == 1
source = source.replace(needle, '''    if os.environ.get("SHARP_MULTIUSER") == "1":
        from hermes_constants import get_hermes_home
        home = Path(get_hermes_home())
        if home == Path("/opt/data"):
            return Path("/run/sharp-providers")
        if home == Path("/opt/data/profiles/signup-1"):
            return Path("/run/signup-providers")
        return Path("/run/tenant-providers") / home.name
''' + needle)
managed.write_text(source)


def patch(path, replacements):
    source = Path('/opt/hermes/gateway', path)
    text = source.read_text(encoding='utf-8')
    for old, new in replacements:
        if text.count(old) != 1:
            raise RuntimeError(f'Hermes run event patch does not match {source}: {old}')
        text = text.replace(old, new)
    source.write_text(text, encoding='utf-8')


patch('platforms/api_server_runs.py', [
    ('        ("POST", "/v1/runs", self._handle_runs),',
     '        ("POST", "/v1/run-receipt", self._handle_sharp_run_receipt),\n'
     '        ("POST", "/v1/runs", self._handle_runs),'),
    ('def _accepted_response(run_id: str,',
     '''async def _handle_sharp_run_receipt(self, request, *, _api_server):
    auth_error = self._check_auth(request)
    if auth_error is not None:
        return auth_error
    key = request.headers.get("Idempotency-Key", "")
    try:
        if str(uuid.UUID(key)) != key:
            raise ValueError
    except ValueError:
        return _json_error(_api_server._openai_error, "Invalid run key", status=400)
    scope = self._run_idempotency_scope(request)
    outcome, record = await asyncio.to_thread(self._run_idempotency_store.find_or_close, scope, key)
    if outcome == "closed":
        return web.json_response({"status": "closed"})
    return web.json_response({"run_id": record["run_id"]})


def _accepted_response(run_id: str,'''),
    ('            _push(_run_event(run_id, event_type, **event_fields))',
     '            if event_type == "reasoning.available":\n'
     '                event_fields["text"] = redact_sensitive_text(event_fields["text"], force=True)\n'
     '            _push(_run_event(run_id, event_type, **event_fields))'),
    ('    def _interim_cb(text: str, *, already_streamed: bool = False) -> None:',
     '    def _reasoning_cb(delta: str) -> None:\n'
     '        if delta and run_id in self._run_streams:\n'
     '            with suppress(Exception):\n'
     '                delta = _api_server.redact_sensitive_text(delta, force=True)\n'
     '                loop.call_soon_threadsafe(run.put_event, _run_event(run_id, "reasoning.delta", delta=delta))\n\n'
     '    def _interim_cb(text: str, *, already_streamed: bool = False) -> None:'),
    ('            with observe_api_controls(run.admission, _control_cb):',
     '            def _reasoning_progress(event_type, *args, **kwargs):\n'
     '                if event_type == "reasoning.available":\n'
     '                    tool_cb(event_type, *args, **kwargs)\n\n'
     '            with observe_api_controls(run.admission, _control_cb):'),
    ('                    run.admission, stream_delta_callback=_text_cb,',
     '                    run.admission, stream_delta_callback=_text_cb, reasoning_callback=_reasoning_cb,\n'
     '                    interim_assistant_callback=_interim_cb, tool_progress_callback=_reasoning_progress,'),
    ('                    interim_assistant_callback=_interim_cb, **run.agent_kwargs)',
     '                    interim_assistant_callback=_interim_cb, reasoning_callback=_reasoning_cb, **run.agent_kwargs)'),
])
patch('platforms/api_server.py', [
    ('    _handle_get_run = _run_route_delegate("_handle_get_run")',
     '    _handle_sharp_run_receipt = _run_route_delegate("_handle_sharp_run_receipt")\n'
     '    _handle_get_run = _run_route_delegate("_handle_get_run")'),
])
patch('session_api_turn.py', [
    ("    if kwargs.get('tool_progress_callback') is not None and not observer.keys() & _TOOL_SINKS:\n"
     '        # Progress-only (the session chat stream): the producer\'s own tool.started / tool.completed\n'
     '        # events with its preview and failure verdict. Structured observers keep only theirs.\n',
     "    if kwargs.get('tool_progress_callback') is not None:\n"),
])
