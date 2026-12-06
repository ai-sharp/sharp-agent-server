import os
import asyncio
import hashlib
import json
import tempfile
from pathlib import Path

import yaml
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client

async def windows_tools():
    params = StdioServerParameters(command='/opt/hermes/.venv/bin/python', args=['/opt/sharp/windows.py'],
                                  env={**os.environ, 'HERMES_HOME': '/opt/data'})
    async with stdio_client(params) as (read, write):
        async with ClientSession(read, write) as session:
            await session.initialize()
            return [tool.model_dump(mode='json', exclude_none=True) for tool in (await session.list_tools()).tools]

def qwen_context_size():
    value = os.environ.get("SHARP_QWEN_CONTEXT_SIZE")
    if value is None:
        return None
    if not value.isascii() or not value.isdecimal() or not 8192 <= int(value) <= 65536:
        raise ValueError("SHARP_QWEN_CONTEXT_SIZE must be an integer from 8192 to 65536")
    return int(value)


context_size = qwen_context_size()
local_model = os.environ.get("SHARP_QWEN_MODEL", "qwen3.5:2b")
tools = asyncio.run(windows_tools())

def configure(state):
    path = state / "config.yaml"
    config = yaml.safe_load(path.read_text()) or {} if path.exists() else {}
    config.setdefault("model", {"provider": "custom", "base_url": "http://inference:8080/v1", "default": local_model, "api_key": "local-inference", "supports_vision": True})
    config.setdefault("gateway", {})["multiplex_profiles"] = True
    title = config.setdefault("auxiliary", {}).setdefault("title_generation", {})
    title.update(enabled=False, model_upgrade_enabled=False)
    name = state.name if state.parent.name == "profiles" else "default"
    index = 0 if name == "default" else 1 if name == "signup-1" else int(name.split('-')[1])
    cwd = f"/projects/users/{name}" if index > 1 else f"/projects/{name}"
    Path(cwd).mkdir(parents=True, exist_ok=True)
    Path(cwd).chmod(0o555)
    config["terminal"] = {"backend": "ssh", "cwd": cwd, "timeout": 180,
        "ssh_host": "runner", "ssh_port": 2222, "ssh_user": f"tenant{index}",
        "ssh_key": str(state / "workspace-ssh-key"), "lifetime_seconds": 180, "env_passthrough": []}
    config["approvals"] = {"mode": "manual", "unattended_mode": "deny"}
    api_tools = config.setdefault("platform_toolsets", {}).setdefault("api_server", ["terminal", "file"])
    for tool in ("web", "browser", "delegation"):
        if tool not in api_tools:
            api_tools.append(tool)
    web = config.setdefault("web", {})
    web.setdefault("search_backend", "ddgs")
    web.setdefault("extract_backend", "firecrawl")
    config.setdefault("browser", {}).setdefault("cloud_provider", "local")
    model = config.get("model")
    proxy_url = os.environ.get("SHARP_QWEN_URL")
    if isinstance(model, dict) and model.get("base_url", "") in ("http://inference:8080/v1", proxy_url) and model.get("default") in ("qwen3.5:0.8b", "qwen3.5:2b", local_model):
        model["default"] = local_model
        model.setdefault("supports_vision", True)
        if context_size is not None:
            model["context_length"] = context_size
        if proxy_url:
            key = next(line.split("=", 1)[1] for line in (state / ".env").read_text().splitlines() if line.startswith("API_SERVER_KEY="))
            model["base_url"] = proxy_url
            model["api_key"] = hashlib.sha256(("sharp-agent-local-inference:" + key).encode()).hexdigest()
    windows = config.setdefault("mcp_servers", {})
    if "mcp-windows" not in api_tools:
        api_tools.append("mcp-windows")
    windows["windows"] = {
        "command": "/opt/hermes/.venv/bin/python",
        "args": ["/opt/sharp/windows.py"],
        "timeout": 215,
        "lazy": True,
        "idle_timeout_seconds": 180,
    }
    fingerprint = hashlib.sha256(json.dumps(dict(command=windows['windows']['command'], args=windows['windows']['args'],
        url=None, transport=None, tools_include=[], tools_exclude=[]), sort_keys=True, separators=(',', ':')).encode()).hexdigest()[:16]
    cache = state / 'cache'
    cache.mkdir(exist_ok=True)
    manifest = cache / 'mcp_schema_cache.json'
    manifest.write_text(json.dumps({'windows': dict(fingerprint=fingerprint, tools=tools, utility_tools=[])}))
    manifest.chmod(0o600)
    os.chown(cache, 10000, 10000)
    os.chown(manifest, 10000, 10000)
    with tempfile.NamedTemporaryFile(mode="w", dir=state, prefix=".sharp-config.", delete=False) as stream:
        os.fchown(stream.fileno(), 10000, 10000)
        yaml.safe_dump(config, stream, sort_keys=False)
    Path(stream.name).replace(path)

root = Path("/opt/data")
configure(root)
for home in (root / "profiles").iterdir():
    if home.is_dir():
        configure(home)
