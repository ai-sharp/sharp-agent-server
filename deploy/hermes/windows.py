import asyncio
import json
import os
from pathlib import Path
import urllib.request

from mcp.server.mcpserver import MCPServer
from mcp.types import ImageContent, TextContent

server = MCPServer("windows")
key = next(line.split("=", 1)[1] for line in (Path(os.environ['HERMES_HOME']) / '.env').read_text().splitlines() if line.startswith("API_SERVER_KEY="))


def request(kind, **arguments):
    req = urllib.request.Request(
        "http://app:8080/internal/windows",
        data=json.dumps(dict(kind=kind, **arguments)).encode(),
        headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"},
    )
    try:
        with urllib.request.urlopen(req, timeout=205) as response:
            result = json.load(response)
    except urllib.error.URLError as error:
        return [TextContent(type="text", text=f"Windows operation unavailable: {error}")]
    image = result.pop("image", None)
    content = [TextContent(type="text", text=json.dumps(result, ensure_ascii=False))]
    if image:
        content.append(ImageContent(type="image", mimeType="image/jpeg", data=image))
    return content


@server.tool(structured_output=False)
async def computer(action: str, window: str = "", element: str = "", path: str = "", arguments: str = "",
                   text: str = "", x: int = -1, y: int = -1, button: str = "left", mode: str = "replace",
                   state: str = "visible", seconds: int = 10) -> list[TextContent | ImageContent]:
    """Control the user's Windows applications through Desktop. Actions: launch, windows, tree, screenshot, click, type, keys, scroll, wait, close. First list windows, select window by id/title and inspect tree. Use element ids from tree for click/type/scroll, or x/y from the latest screenshot of the same window. path and arguments launch an application; keys uses text such as 'ctrl+s'; type uses text and mode replace/insert; wait uses state and seconds. Requests follow the Desktop user's confirmation mode. Never enter secrets. Use mcp__windows__project_command for shell commands."""
    values = dict(action=action, window=window, element=element, path=path, arguments=arguments,
                  text=text, x=x, y=y, button=button, mode=mode, state=state, seconds=seconds)
    return await asyncio.to_thread(request, "computer", arguments={key: value for key, value in values.items() if value != ""})


@server.tool(structured_output=False)
async def project_list(path: str = ".", offset: int = 0) -> list[TextContent | ImageContent]:
    """List the selected Windows project's directory. Use a relative path and follow next_offset for more entries."""
    return await asyncio.to_thread(request, "project_list", path=path, offset=offset)


@server.tool(structured_output=False)
async def project_read(path: str, offset: int = 0) -> list[TextContent | ImageContent]:
    """Read text in the selected Windows project. Use a relative path and follow next_offset for the next chunk."""
    return await asyncio.to_thread(request, "project_read", path=path, offset=offset)


@server.tool(structured_output=False)
async def project_patch(patch: str) -> list[TextContent | ImageContent]:
    """Apply a text patch in the selected Windows project. Use relative paths and wrap the patch in *** Begin Patch and *** End Patch. Use *** Add File:, *** Update File: or *** Delete File:, optional *** Move to:, and @@ hunks with space/minus/plus prefixes. Read files first for exact context."""
    return await asyncio.to_thread(request, "project_patch", text=patch)


@server.tool(structured_output=False)
async def project_command(command: str, path: str = ".", timeout_seconds: int = 60) -> list[TextContent | ImageContent]:
    """Ask the Desktop user to run a PowerShell command on Windows. Set path to a directory relative to the selected project, and timeout_seconds from 1 to 120. Returns the command output and exit status."""
    return await asyncio.to_thread(request, "project_command", text=command, path=path, seconds=timeout_seconds)


if __name__ == "__main__":
    server.run()
