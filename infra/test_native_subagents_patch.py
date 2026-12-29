"""Offline pinned v0.14.2 adapter acceptance. Run with a local upstream source path."""
import argparse
import ast
import asyncio
import importlib.util
import shutil
import sys
import tempfile
from datetime import timedelta
from pathlib import Path
from types import ModuleType, SimpleNamespace

from patch_native_subagents import patch

PARENT = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
TURN = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
CHILD = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
CHILD_TURN = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
DELEGATION = "deleg_abcd0123"
KEY = "A" * 43


class HTTPException(Exception):
    def __init__(self, status_code, detail):
        self.status_code = status_code
        super().__init__(detail)


class Chats:
    row = None

    @classmethod
    async def get_chat_by_id(cls, chat_id):
        assert chat_id == CHILD
        return cls.row


def module(name, **values):
    m = ModuleType(name)
    for key, value in values.items():
        setattr(m, key, value)
    sys.modules[name] = m
    return m


def load_function(root, path, name, bindings):
    tree = ast.parse((root / path).read_text())
    node = next(n for n in tree.body if isinstance(n, (ast.FunctionDef, ast.AsyncFunctionDef)) and n.name == name)
    node.returns = None
    for arg in node.args.args + node.args.kwonlyargs:
        arg.annotation = None
    scope = dict(bindings)
    exec(compile(ast.fix_missing_locations(ast.Module(body=[node], type_ignores=[])), path, "exec"), scope)
    return scope[name]


async def verify(root):
    module("fastapi", HTTPException=HTTPException)
    module("open_webui")
    module("open_webui.models")
    module("open_webui.models.chats", Chats=Chats)
    module("open_webui.utils")
    name = "open_webui.utils.hhc_subagents"
    spec = importlib.util.spec_from_file_location(name, root / "utils/hhc_subagents.py")
    helper = importlib.util.module_from_spec(spec)
    sys.modules[name] = helper
    spec.loader.exec_module(helper)

    alice = SimpleNamespace(id="local-alice", email="alice@staff.invalid", role="user")
    bob = SimpleNamespace(id="local-bob", email="bob@staff.invalid", role="user")
    request = SimpleNamespace(
        headers={helper.RUN_HEADER: KEY},
        state=SimpleNamespace(auth_type="jwt", claims={"id":alice.id,"typ":"session"}),
    )
    metadata = {"chat_id":PARENT,"message_id":TURN}
    parent = helper.parent_run(request, {"id":alice.id}, metadata)
    assert parent and parent.key == KEY
    assert helper.parent_run(request, {"id":bob.id}, metadata) is None
    assert helper.parent_run(request, {"id":alice.id}, {"chat_id":"temporary:bad","message_id":TURN}) is None
    request.state.claims["typ"] = "automation"
    assert helper.parent_run(request, {"id":alice.id}, metadata) is None
    request.state.claims["typ"] = "session"
    request.state.subagent = True
    assert helper.parent_run(request, {"id":alice.id}, metadata) is None
    request.state.subagent = False

    signed = {}
    async def build_internal_request(app, path, source):
        assert path == "/api/v1/subagents/internal"
        return SimpleNamespace(state=SimpleNamespace())
    async def get_auth_by_id(user_id):
        assert user_id == alice.id
        return SimpleNamespace(session_stamp="fixture")
    def create_token(data, expires_delta):
        signed.update(data)
        assert expires_delta == timedelta(hours=1)
        return "synthetic-signed-child"
    build = load_function(root,"utils/subagents.py","_build_request",{
        "build_internal_request":build_internal_request, "Auths":SimpleNamespace(get_auth_by_id=get_auth_by_id),
        "timedelta":timedelta,"create_token":create_token,"HTTPAuthorizationCredentials":SimpleNamespace,
    })
    request.app = object()
    marks = helper.child_claims(parent, CHILD, CHILD_TURN, DELEGATION)
    child_request = await build(request, alice.id, internal=True, hhc_claims=marks)
    assert child_request.state.internal and child_request.state.token.credentials=="synthetic-signed-child"
    assert signed == {**marks,"id":alice.id,"typ":"subagent","session_stamp":"fixture"}
    assert KEY not in str(signed)

    # A verified child JWT is accepted only if its committed upstream row is
    # a foreground child of the exact parent turn. A forked meta row fails.
    child_request.state.auth_type="jwt"
    child_request.state.claims=signed
    Chats.row=SimpleNamespace(user_id=alice.id,meta={
        "internal":True,"type":"subagent","mode":"foreground","parent_chat_id":PARENT,
        "parent_message_id":TURN,"delegation_id":DELEGATION,
    })
    proof=await helper.inspect_child(child_request,alice)
    assert proof["binding"]==marks["hhc_run_binding"] and proof["parent"]==PARENT
    for bad in (
        {"forked_from":CHILD},{"mode":"background"},{"parent_chat_id":TURN},
        {"delegation_id":"deleg_01234567"},
    ):
        original=Chats.row.meta.copy()
        Chats.row.meta.update(bad)
        try:
            await helper.inspect_child(child_request,alice)
            raise AssertionError("mismatched row accepted")
        except HTTPException as e:
            assert e.status_code==401
        Chats.row.meta=original
    try:
        await helper.inspect_child(child_request,bob)
        raise AssertionError("foreign local user accepted")
    except HTTPException as e:
        assert e.status_code==401

    bindings={
        "ENABLE_FORWARD_USER_INFO_HEADERS":True,"FORWARD_SESSION_INFO_HEADER_CHAT_ID":"X-OpenWebUI-Chat-Id",
        "FORWARD_SESSION_INFO_HEADER_MESSAGE_ID":"X-OpenWebUI-Message-Id",
        "include_user_info_headers":lambda h,u,**kw:{**h,"X-OpenWebUI-User-Id":u.id},
        "bearer_auth_header":lambda token:{"Authorization":"Bearer "+token} if token else {},
    }
    model=load_function(root,"utils/headers.py","get_headers_and_cookies",bindings)
    mcp=load_function(root,"utils/tools.py","build_tool_server_headers",bindings)
    child_meta={"chat_id":CHILD,"message_id":CHILD_TURN}
    h,_=await model(request,helper.LOCAL_MODEL,"local-only",{},metadata,alice)
    assert helper.RUN_HEADER not in h
    try:
        await model(child_request,helper.LOCAL_MODEL,"local-only",{},child_meta,alice)
        raise AssertionError("lost internal execution context accepted")
    except ValueError:
        pass
    context=helper.current_child.set(helper.ChildRun(parent,CHILD,CHILD_TURN,DELEGATION,child_request.state.token.credentials))
    try:
        async def event():
            h,_=await model(child_request,helper.LOCAL_MODEL,"local-only",{},child_meta,alice)
            assert h[helper.RUN_HEADER]==KEY and h[helper.CHILD_HEADER]=="synthetic-signed-child"
            assert h["Authorization"]=="Bearer local-only"
            h,_=await mcp({"url":helper.LOCAL_MCP,"auth_type":"session"},child_request,alice,"hhc",child_meta)
            assert h["Authorization"]=="Bearer synthetic-signed-child" and h[helper.RUN_HEADER]==KEY
            assert helper.child_headers(helper.LOCAL_MODEL+"/embeddings",alice,embedding=True)[helper.RUN_HEADER]==KEY
            for bad in (
                (helper.LOCAL_MODEL,bob,child_meta),
                ("https://external.invalid",alice,child_meta),
                (helper.LOCAL_MODEL,alice,metadata),
            ):
                try:
                    await model(child_request,bad[0],"fixture",{},bad[2],bad[1])
                    raise AssertionError("wrong context or external URL accepted")
                except ValueError:
                    pass
            try:
                await mcp({"url":"https://external.invalid/mcp","auth_type":"session"},child_request,alice,"hhc",child_meta)
                raise AssertionError("external child session token forwarded")
            except ValueError:
                pass
        await asyncio.create_task(event())
    finally:
        helper.current_child.reset(context)
    assert helper.current_child.get() is None

    # Run the copied upstream tool entry point; even a model requesting
    # background=True cannot create a detached task.
    async def delegate(*args, **kwargs):
        assert kwargs["background"] is False
        return "foreground"
    module("open_webui.utils.subagents", delegate=delegate)
    tool=load_function(root,"tools/builtin.py","delegate_task",{})
    assert await tool("fixture",background=True,__request__=request,__user__={"id":alice.id})=="foreground"

    # The actual route must use Open WebUI's verified-user dependency, never
    # an untrusted JWT parser or unauthenticated local identity header.
    main=ast.parse((root/"main.py").read_text())
    route=next(node for node in main.body if isinstance(node,ast.AsyncFunctionDef) and node.name=="hhc_validate_child")
    assert ast.unparse(route.args.defaults[0])=="Depends(get_verified_user)"
    assert "include_in_schema=False" in ast.unparse(route.decorator_list[0])


def main():
    parser=argparse.ArgumentParser()
    parser.add_argument("source",type=Path)
    parser.add_argument("--already-patched", action="store_true",
                        help="Exercise the actual immutable image instead of patching a disposable copy.")
    args=parser.parse_args()
    if args.already_patched:
        asyncio.run(verify(args.source))
    else:
        paths=("utils/subagents.py","utils/headers.py","utils/tools.py","tools/builtin.py","retrieval/utils.py","main.py")
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            for path in paths:
                (root/path).parent.mkdir(parents=True,exist_ok=True)
                shutil.copyfile(args.source/path,root/path)
            patch(root)
            asyncio.run(verify(root))
    print("Pinned upstream patch: signed child claims, verified identity/row, actual async headers and foreground tool passed")


if __name__=="__main__":
    main()
