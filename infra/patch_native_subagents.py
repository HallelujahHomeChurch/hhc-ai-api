"""Patch the pinned Open WebUI v0.14.2 source for foreground HHC delegates.

Every anchor must match once, so future upstream upgrades must explicitly
re-verify the identity and header propagation contracts.
"""
import argparse
from pathlib import Path


HELPER = r'''"""Private HHC foreground execution context. Never forward to external origins."""
import re
from contextvars import ContextVar
from dataclasses import dataclass
from hashlib import sha256
from uuid import UUID

from fastapi import HTTPException
from open_webui.models.chats import Chats

RUN_HEADER = "X-HHC-Native-Run"
CHILD_HEADER = "X-HHC-Native-Child"
LOCAL_MODEL = "http://127.0.0.1:8082"
LOCAL_MCP = LOCAL_MODEL + "/mcp"


@dataclass(frozen=True)
class ParentRun:
    key: str
    user: str
    chat: str
    turn: str


@dataclass(frozen=True)
class ChildRun:
    parent: ParentRun
    chat: str
    turn: str
    delegation: str
    token: str


current_child = ContextVar("hhc_foreground_child", default=None)


def valid_uuid(value):
    try:
        parsed = UUID(value)
        return parsed.version == 4 and str(parsed) == value
    except (TypeError, ValueError, AttributeError):
        return False


def parent_run(request, user, metadata):
    claims = getattr(request.state, "claims", {})
    identity = user.get("id")
    key = request.headers.get(RUN_HEADER, "")
    chat, turn = metadata.get("chat_id"), metadata.get("message_id")
    if (
        not identity
        or getattr(request.state, "auth_type", None) != "jwt"
        or getattr(request.state, "internal", False)
        or getattr(request.state, "subagent", False)
        or claims.get("typ", "session") != "session"
        or claims.get("id") != identity
        or not re.fullmatch("[A-Za-z0-9_-]{43}", key)
        or not valid_uuid(chat)
        or not valid_uuid(turn)
    ):
        return None
    return ParentRun(key, identity, chat, turn)


def child_claims(parent, chat, turn, delegation):
    return {
        "hhc_run_binding": sha256(parent.key.encode()).hexdigest(),
        "hhc_parent_chat": parent.chat,
        "hhc_parent_turn": parent.turn,
        "hhc_child_chat": chat,
        "hhc_child_turn": turn,
        "hhc_delegation": delegation,
    }


def child_headers(url, user, metadata=None, *, mcp_server=None, embedding=False):
    child = current_child.get()
    if child is None:
        return {}
    if mcp_server is not None:
        allowed = mcp_server == "hhc" and url == LOCAL_MCP
    else:
        allowed = url in {LOCAL_MODEL, LOCAL_MODEL + "/chat/completions", LOCAL_MODEL + "/embeddings", LOCAL_MODEL + "/models"}
    if not allowed or (user is not None and child.parent.user != user.id):
        raise ValueError("HHC child cannot use another user or server")
    if not embedding and metadata:
        if metadata.get("chat_id") not in (None, child.chat) or metadata.get("message_id") not in (None, child.turn):
            raise ValueError("HHC child execution context mismatch")
    return {RUN_HEADER: child.parent.key, CHILD_HEADER: child.token}


def request_child_headers(request, url, user, metadata=None, *, mcp_server=None):
    if getattr(request.state, "internal", False) and current_child.get() is None:
        raise ValueError("HHC child execution context unavailable")
    return child_headers(url, user, metadata, mcp_server=mcp_server)


async def inspect_child(request, user):
    """Existing WebUI get_verified_user has checked the JWT/session_stamp."""
    claims = getattr(request.state, "claims", {})
    parent = claims.get("hhc_parent_chat")
    turn = claims.get("hhc_parent_turn")
    child = claims.get("hhc_child_chat")
    child_turn = claims.get("hhc_child_turn")
    delegation = claims.get("hhc_delegation")
    binding = claims.get("hhc_run_binding")
    if (
        getattr(request.state, "auth_type", None) != "jwt"
        or claims.get("typ") != "subagent"
        or claims.get("id") != user.id
        or user.role != "user"
        or not all(valid_uuid(value) for value in (parent, turn, child, child_turn))
        or parent == child
        or not isinstance(delegation, str) or not re.fullmatch("deleg_[a-f0-9]{8}", delegation)
        or not isinstance(binding, str) or not re.fullmatch("[a-f0-9]{64}", binding)
    ):
        raise HTTPException(status_code=401, detail="Invalid child execution")
    chat = await Chats.get_chat_by_id(child)
    meta = (chat.meta or {}) if chat else {}
    if (
        not chat or chat.user_id != user.id
        or meta.get("type") != "subagent"
        or meta.get("internal") is not True
        or meta.get("mode") != "foreground"
        or meta.get("parent_chat_id") != parent
        or meta.get("parent_message_id") != turn
        or meta.get("delegation_id") != delegation
        or meta.get("forked_from")
    ):
        raise HTTPException(status_code=401, detail="Invalid child execution")
    return {
        "user_id": user.id, "email": user.email, "role": user.role, "type": "subagent",
        "binding": binding, "parent": parent, "parent_turn": turn, "child": child,
        "child_turn": child_turn, "delegation": delegation,
    }
'''


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f"v0.14.2 anchor mismatch: {old[:90]!r}")
    return text.replace(old, new)


def patch_file(path, changes):
    text = path.read_text()
    for old, new in changes:
        text = replace_once(text, old, new)
    compile(text, str(path), "exec")
    path.write_text(text)


def patch(root):
    utils = root / "utils"
    helper = utils / "hhc_subagents.py"
    if helper.exists():
        raise ValueError("HHC patch already applied")
    compile(HELPER, str(helper), "exec")
    helper.write_text(HELPER)

    p = utils / "subagents.py"
    patch_file(p, [
        ("async def _build_request(source: Request, user_id: str, *, internal: bool) -> Request:",
         "async def _build_request(source: Request, user_id: str, *, internal: bool, hhc_claims: dict | None = None) -> Request:"),
        ("data={'id': user_id, 'typ': 'subagent', 'session_stamp': auth.session_stamp},",
         "data={**(hhc_claims or {}), 'id': user_id, 'typ': 'subagent', 'session_stamp': auth.session_stamp},"),
        ("    # A channel can't be continued later, and an automation's run ends with its reply.\n"
         "    background = background and is_saved_chat_id(parent_chat_id) and not metadata.get('automation_id')",
         "    from open_webui.utils.hhc_subagents import parent_run, child_claims, ChildRun, current_child\n"
         "    parent = parent_run(request, user_data, metadata)\n"
         "    if not parent or parent.chat != parent_chat_id or parent.turn != parent_message_id:\n"
         "        return 'Error: HHC foreground delegation requires a live parent chat.'\n"
         "    background = False"),
        ("    features = copy.deepcopy(metadata.get('features') or {})\n",
         "    features = copy.deepcopy(metadata.get('features') or {})\n"
         "    features.pop('memory', None)\n    features.pop('code_interpreter', None)\n"),
        ("        system_messages = add_or_update_system_message(\n",
         "        for message in chat_context.get('messages', []):\n"
         "            content = message.get('content')\n"
         "            if message.get('role') == 'system' and isinstance(content, str) and content.startswith('HHC-PREFERENCE-'):\n"
         "                _, _, message['content'] = content.partition('\\n')\n"
         "        system_messages = add_or_update_system_message(\n"),
        ("            child_request = await _build_request(request, user.id, internal=True)",
         "            child_request = await _build_request(request, user.id, internal=True,\n"
         "                hhc_claims=child_claims(parent, chat_id, assistant_message_id, delegation_id))"),
        ("            await request.app.state.CHAT_COMPLETION_HANDLER(child_request, form_data, user=user)",
         "            execution = ChildRun(parent, chat_id, assistant_message_id, delegation_id, child_request.state.token.credentials)\n"
         "            context_token = current_child.set(execution)\n"
         "            try:\n"
         "                await request.app.state.CHAT_COMPLETION_HANDLER(child_request, form_data, user=user)\n"
         "            finally:\n"
         "                current_child.reset(context_token)"),
    ])

    p = utils / "tools.py"
    text = p.read_text()
    start = text.index("async def build_tool_server_headers(")
    end = text.index("\nasync def connect_mcp_server(", start)
    section = replace_once(text[start:end], "    return headers, cookies\n",
        "    from open_webui.utils.hhc_subagents import request_child_headers\n"
        "    headers.update(request_child_headers(request, connection.get('url', ''), user, metadata, mcp_server=server_id))\n"
        "    return headers, cookies\n")
    text = text[:start] + section + text[end:]
    text = replace_once(text,
        "        if is_saved_chat_id(metadata.get('chat_id')):\n"
        "            builtin_functions.append(send_message)\n"
        "        if not getattr(request.state, 'subagent', False):\n"
        "            builtin_functions.extend([delegate_task, timer])",
        "        from open_webui.utils.hhc_subagents import parent_run\n"
        "        if parent_run(request, user, metadata):\n"
        "            builtin_functions.append(delegate_task)")
    compile(text, str(p), "exec")
    p.write_text(text)

    patch_file(utils / "headers.py", [
        ("    return headers, cookies\n",
         "    from open_webui.utils.hhc_subagents import request_child_headers\n"
         "    headers.update(request_child_headers(request, url, user, metadata))\n"
         "    return headers, cookies\n"),
    ])
    p = root / "tools" / "builtin.py"
    text = p.read_text()
    start = text.index("async def delegate_task(")
    end = text.index("\nasync def send_message(", start)
    section = replace_once(text[start:end], "    background: bool = True,", "    background: bool = False,")
    section = replace_once(section, "        background=background,", "        background=False,")
    section = replace_once(section,
        "    :param background: Return immediately; the report comes back to this chat by itself.\n"
        "        Set to false only when this reply cannot go on without the result",
        "    :param background: Foreground only. The lead waits for the result.")
    text = text[:start] + section + text[end:]
    compile(text, str(p), "exec")
    p.write_text(text)

    p = root / "retrieval" / "utils.py"
    text = p.read_text()
    for name in ("generate_openai_batch_embeddings", "agenerate_openai_batch_embeddings"):
        start = text.index("def " + name + "(")
        pos = text.index("    if ENABLE_FORWARD_USER_INFO_HEADERS and user:\n        headers = include_user_info_headers(headers, user)\n", start)
        end = pos + len("    if ENABLE_FORWARD_USER_INFO_HEADERS and user:\n        headers = include_user_info_headers(headers, user)\n")
        text = text[:end] + ("    from open_webui.utils.hhc_subagents import child_headers\n"
                             "    headers.update(child_headers(url + '/embeddings', user, embedding=True))\n") + text[end:]
    compile(text, str(p), "exec")
    p.write_text(text)

    patch_file(root / "main.py", [
        ("@app.post('/api/chat/completions')\n",
         "@app.get('/api/v1/subagents/hhc-validate', include_in_schema=False)\n"
         "async def hhc_validate_child(request: Request, user=Depends(get_verified_user)):\n"
         "    from open_webui.utils.hhc_subagents import inspect_child\n"
         "    return await inspect_child(request, user)\n\n\n"
         "@app.post('/api/chat/completions')\n"),
    ])


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("source", type=Path)
    patch(parser.parse_args().source)
