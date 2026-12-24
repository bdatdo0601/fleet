package assistant

const pythonCodeShimSource = `import ast
import asyncio
import concurrent.futures
import datetime
import inspect
import json
import math
import os
import pathlib
import re
import sys
import traceback
import types
import urllib.error
import urllib.request


class ToolError(Exception):
    def __init__(self, message, code="tool_error", approval_id="", note=""):
        super().__init__(message)
        self.code = code
        self.approval_id = approval_id
        self.note = note


_NO_PROXY_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def _bridge_post(path, payload):
    base = os.environ["FLEET_TOOL_BRIDGE_URL"].rstrip("/")
    tok = os.environ["FLEET_TOOL_BRIDGE_TOKEN"]
    body = json.dumps(payload).encode("utf-8")
    req = urllib.request.Request(
        base + path,
        data=body,
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + tok,
        },
        method="POST",
    )
    try:
        with _NO_PROXY_OPENER.open(req, timeout=660) as resp:
            data = json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            err_obj = json.loads(raw)
        except Exception:
            raise ToolError(raw or str(exc), code=f"http_{exc.code}") from None
        raise ToolError(
            err_obj.get("error") or str(exc),
            code=err_obj.get("code") or f"http_{exc.code}",
            approval_id=err_obj.get("approval_id") or "",
            note=err_obj.get("note") or "",
        ) from None
    if not data.get("ok"):
        raise ToolError(
            data.get("error") or "tool call failed",
            code=data.get("code") or "tool_error",
            approval_id=data.get("approval_id") or "",
            note=data.get("note") or "",
        )
    return data.get("result")


class _ToolCallable:
    def __init__(self, tool_name):
        self._tool_name = tool_name

    def __call__(self, *args, **kwargs):
        call_args = dict(kwargs)
        payload = {"tool": self._tool_name, "args": call_args}
        if args:
            if len(args) == 1 and isinstance(args[0], dict):
                merged = dict(args[0])
                merged.update(call_args)
                payload["args"] = merged
            else:
                payload["positional_args"] = list(args)
        return _bridge_post("/v1/call", payload)


class _NamespaceProxy:
    def __init__(self, prefix):
        self._prefix = prefix

    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        return _ToolCallable(f"{self._prefix}.{name}")


class _MCPNamespaceProxy:
    def __getattr__(self, server):
        if server.startswith("_"):
            raise AttributeError(server)
        return _NamespaceProxy(f"mcp.{server}")


_NS_NAMES = {
    "fleet",
    "vault",
    "host",
    "sandbox",
    "skill",
    "custom",
    "custom_admin",
    "action_admin",
    "config",
    "mcp_admin",
    "creds",
    "timer",
    "ui",
    "util",
}


class _ToolsAPI:
    def call(self, tool_name, args=None, **kwargs):
        payload = dict(args) if isinstance(args, dict) else {}
        payload.update(kwargs)
        return _bridge_post("/v1/call", {"tool": tool_name, "args": payload})

    def search(self, query="", namespace="", limit=15, include_interfaces=False):
        return _bridge_post("/v1/search", {
            "query": query,
            "namespace": namespace,
            "lang": "python",
            "limit": limit,
            "include_interfaces": bool(include_interfaces),
        })

    def list(self, namespace="", limit=40):
        return self.search(query="", namespace=namespace, limit=limit)

    def namespaces(self):
        resp = self.search(query="", limit=1)
        if isinstance(resp, dict):
            return resp.get("namespaces") or {}
        return {}

    def list_namespaces(self):
        return self.namespaces()

    def info(self, *names, **kwargs):
        flat = []
        raw_names = names
        if not raw_names and "names" in kwargs:
            raw_names = (kwargs["names"],)
        for item in raw_names:
            if isinstance(item, (list, tuple)):
                flat.extend(str(x) for x in item)
            else:
                flat.append(str(item))
        return _bridge_post("/v1/info", {"names": flat, "lang": "python"})

    def parallel(self, *calls, max_concurrency=None):
        if len(calls) == 1 and isinstance(calls[0], (list, tuple)) and not (
            len(calls[0]) == 2
            and isinstance(calls[0][0], str)
            and (isinstance(calls[0][1], dict) or callable(calls[0][1]))
        ):
            calls = calls[0]
        if not calls:
            return []
        max_workers = min(12, len(calls))
        if isinstance(max_concurrency, int) and max_concurrency > 0:
            max_workers = min(max_workers, max_concurrency)

        def _run_one(item):
            if callable(item):
                return item()
            if isinstance(item, (list, tuple)) and len(item) == 2 and callable(item[1]):
                return item[1]()
            if isinstance(item, (list, tuple)) and len(item) >= 1:
                tname = item[0]
                targs = item[1] if len(item) > 1 and isinstance(item[1], dict) else {}
                return self.call(tname, targs)
            if isinstance(item, dict) and "tool" in item:
                return self.call(item["tool"], item.get("args") or {})
            raise TypeError("tools.parallel entries must be callables, (tool_name, args_dict), or {'tool': ..., 'args': ...}")

        with concurrent.futures.ThreadPoolExecutor(max_workers=max_workers) as pool:
            futs = [pool.submit(_run_one, c) for c in calls]
            return [f.result() for f in futs]

    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        if name == "mcp":
            return mcp
        if name in _NS_NAMES:
            return _NamespaceProxy(name)
        if name in ("tools_search", "search"):
            return self.search
        if name in ("tools_info", "info"):
            return self.info
        return _ToolCallable(name)


class _SessionAPI:
    def get(self, key, default=None):
        resp = _bridge_post("/v1/session", {"action": "get", "key": str(key)})
        if isinstance(resp, dict) and resp.get("found"):
            return resp.get("value")
        return default

    def set(self, key, value):
        return _bridge_post("/v1/session", {"action": "set", "key": str(key), "value": value})

    def delete(self, key):
        return _bridge_post("/v1/session", {"action": "delete", "key": str(key)})

    def keys(self):
        resp = _bridge_post("/v1/session", {"action": "keys"})
        if isinstance(resp, dict):
            return resp.get("keys") or []
        return []


tools = _ToolsAPI()
session = _SessionAPI()
fleet = _NamespaceProxy("fleet")
vault = _NamespaceProxy("vault")
host = _NamespaceProxy("host")
sandbox = _NamespaceProxy("sandbox")
skill = _NamespaceProxy("skill")
custom = _NamespaceProxy("custom")
custom_admin = _NamespaceProxy("custom_admin")
action_admin = _NamespaceProxy("action_admin")
config = _NamespaceProxy("config")
mcp_admin = _NamespaceProxy("mcp_admin")
mcp = _MCPNamespaceProxy()
creds = _NamespaceProxy("creds")
timer = _NamespaceProxy("timer")
ui = _NamespaceProxy("ui")
util = _NamespaceProxy("util")


class _ShimModule(types.ModuleType):
    def __init__(self, mod_name, target):
        super().__init__(mod_name)
        self._fleet_target = target

    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        return getattr(self._fleet_target, name)


def _install_shim_modules():
    targets = {
        "tools": tools,
        "session": session,
        "fleet": fleet,
        "vault": vault,
        "host": host,
        "sandbox": sandbox,
        "skill": skill,
        "custom": custom,
        "custom_admin": custom_admin,
        "action_admin": action_admin,
        "config": config,
        "mcp_admin": mcp_admin,
        "mcp": mcp,
        "creds": creds,
        "timer": timer,
        "ui": ui,
        "util": util,
    }
    for mod_name, target in targets.items():
        if mod_name not in sys.modules:
            mod = _ShimModule(mod_name, target)
            if mod_name == "tools":
                for attr in ("call", "search", "list", "namespaces", "list_namespaces", "info", "parallel", "tools_search", "tools_info"):
                    setattr(mod, attr, getattr(target, attr))
            sys.modules[mod_name] = mod


async def _fleet_await(val):
    if inspect.isawaitable(val):
        return await val
    return val


class _AwaitUnwrapper(ast.NodeTransformer):
    def visit_Await(self, node):
        self.generic_visit(node)
        return ast.Await(
            value=ast.Call(
                func=ast.Name(id="_fleet_await", ctx=ast.Load()),
                args=[node.value],
                keywords=[],
            )
        )


def _collect_top_assigned(stmts):
    names = []
    seen = set()

    def _add(name):
        if name and name not in seen:
            seen.add(name)
            names.append(name)

    def _walk_target(target):
        if isinstance(target, ast.Name):
            _add(target.id)
        elif isinstance(target, (ast.Tuple, ast.List)):
            for elt in target.elts:
                _walk_target(elt)

    def _walk_stmts(body):
        for st in body:
            if isinstance(st, ast.Assign):
                for tgt in st.targets:
                    _walk_target(tgt)
            elif isinstance(st, (ast.AugAssign, ast.AnnAssign)):
                _walk_target(st.target)
            elif isinstance(st, (ast.For, ast.AsyncFor)):
                _walk_target(st.target)
                _walk_stmts(st.body)
                _walk_stmts(st.orelse)
            elif isinstance(st, (ast.With, ast.AsyncWith)):
                for item in st.items:
                    if item.optional_vars is not None:
                        _walk_target(item.optional_vars)
                _walk_stmts(st.body)
            elif isinstance(st, ast.If):
                _walk_stmts(st.body)
                _walk_stmts(st.orelse)
            elif isinstance(st, ast.Try):
                _walk_stmts(st.body)
                for h in st.handlers:
                    if h.name:
                        _add(h.name)
                    _walk_stmts(h.body)
                _walk_stmts(st.orelse)
                _walk_stmts(st.finalbody)
            elif isinstance(st, ast.While):
                _walk_stmts(st.body)
                _walk_stmts(st.orelse)
            elif isinstance(st, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                _add(st.name)
            elif isinstance(st, (ast.Import, ast.ImportFrom)):
                for al in st.names:
                    _add(al.asname or al.name.split(".")[0])

    _walk_stmts(stmts)
    return names


def _exec_top_level_await(src, ns):
    indented = "\n".join("    " + ln if ln.strip() else "" for ln in src.splitlines())
    wrapped = "async def __fleet_async_main():\n" + (indented or "    pass")
    tree = ast.parse(wrapped, filename="<code_exec>", mode="exec")
    fn_def = tree.body[0]
    fn_def = _AwaitUnwrapper().visit(fn_def)
    assigned = _collect_top_assigned(fn_def.body)
    if assigned:
        fn_def.body.insert(0, ast.Global(names=assigned))
    if len(fn_def.body) > 0 and isinstance(fn_def.body[-1], ast.Expr):
        fn_def.body[-1] = ast.Return(value=fn_def.body[-1].value)
    tree.body[0] = fn_def
    ast.fix_missing_locations(tree)
    ns["_fleet_await"] = _fleet_await
    exec(compile(tree, "<code_exec>", "exec"), ns)
    result_val = asyncio.run(ns["__fleet_async_main"]())
    return result_val is not None, result_val


def _main():
    _install_shim_modules()
    user_path = os.environ["FLEET_USER_SCRIPT_PATH"]
    res_path = os.environ["FLEET_CODE_RESULT_PATH"]
    if ct_dir := os.environ.get("FLEET_CUSTOM_TOOL_DIR"):
        if ct_dir not in sys.path:
            sys.path.insert(0, ct_dir)
    args_val = {}
    if args_path := os.environ.get("FLEET_CUSTOM_TOOL_ARGS_PATH"):
        try:
            with open(args_path, "r", encoding="utf-8") as afh:
                loaded = json.load(afh)
                if isinstance(loaded, dict):
                    args_val = loaded
        except Exception:
            args_val = {}
    with open(user_path, "r", encoding="utf-8") as fh:
        src = fh.read()

    ns = {
        "__name__": "__main__",
        "tools": tools,
        "tools_search": tools.search,
        "tools_info": tools.info,
        "session": session,
        "ToolError": ToolError,
        "ARGS": args_val,
        "fleet": fleet,
        "vault": vault,
        "host": host,
        "sandbox": sandbox,
        "skill": skill,
        "custom": custom,
        "custom_admin": custom_admin,
        "action_admin": action_admin,
        "config": config,
        "mcp_admin": mcp_admin,
        "mcp": mcp,
        "creds": creds,
        "timer": timer,
        "ui": ui,
        "util": util,
        "json": json,
        "os": os,
        "re": re,
        "math": math,
        "datetime": datetime,
        "pathlib": pathlib,
    }

    has_result = False
    result_val = None
    compiled_body = None
    compiled_last = None
    try:
        tree = ast.parse(src, filename="<code_exec>", mode="exec")
        if tree.body and isinstance(tree.body[-1], ast.Expr):
            last_expr = ast.Expression(tree.body.pop().value)
            if tree.body:
                compiled_body = compile(tree, "<code_exec>", "exec")
            compiled_last = compile(last_expr, "<code_exec>", "eval")
        else:
            compiled_body = compile(tree, "<code_exec>", "exec")
    except SyntaxError as syn_err:
        if "await" in str(syn_err):
            has_result, result_val = _exec_top_level_await(src, ns)
        else:
            raise
    else:
        if compiled_body is not None:
            exec(compiled_body, ns)
        if compiled_last is not None:
            result_val = eval(compiled_last, ns)
            has_result = result_val is not None
    if not has_result and "RESULT" in ns:
        result_val = ns["RESULT"]
        has_result = result_val is not None

    with open(res_path, "w", encoding="utf-8") as fh:
        json.dump({"has_result": has_result, "result": result_val}, fh, default=str)


if __name__ == "__main__":
    try:
        _main()
    except Exception:
        traceback.print_exc()
        sys.exit(1)
`

const tsCodeShimSource = `import * as fs from "node:fs";

export class ToolError extends Error {
  code: string;
  approval_id: string;
  note: string;
  constructor(message: string, code = "tool_error", approvalId = "", note = "") {
    super(message);
    this.name = "ToolError";
    this.code = code;
    this.approval_id = approvalId;
    this.note = note;
  }
}

async function bridgePost(path: string, payload: Record<string, unknown>): Promise<any> {
  const base = (process.env.FLEET_TOOL_BRIDGE_URL || "").replace(/\/+$/, "");
  const tok = process.env.FLEET_TOOL_BRIDGE_TOKEN || "";
  const resp = await fetch(base + path, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "Authorization": "Bearer " + tok,
    },
    body: JSON.stringify(payload),
  });
  const text = await resp.text();
  let data: any;
  try {
    data = JSON.parse(text);
  } catch {
    throw new ToolError(text || ("HTTP " + resp.status), "http_" + resp.status);
  }
  if (!resp.ok || !data?.ok) {
    throw new ToolError(
      data?.error || ("HTTP " + resp.status),
      data?.code || ("http_" + resp.status),
      data?.approval_id || "",
      data?.note || "",
    );
  }
  return data.result;
}

function callToolPayload(tool: string, args: unknown = {}): Record<string, unknown> {
  if (args !== undefined && args !== null && (typeof args !== "object" || Array.isArray(args))) {
    return { tool, args: {}, positional_args: [args] };
  }
  return { tool, args: (args as Record<string, unknown>) || {} };
}

function makeNamespace(prefix: string): any {
  return new Proxy(
    {},
    {
      get(_target, prop) {
        if (typeof prop !== "string" || prop.startsWith("_")) {
          return undefined;
        }
        return (args: unknown = {}) =>
          bridgePost("/v1/call", callToolPayload(prefix + "." + prop, args));
      },
    },
  );
}

export const mcp: any = new Proxy(
  {},
  {
    get(_target, server) {
      if (typeof server !== "string" || server.startsWith("_")) {
        return undefined;
      }
      return makeNamespace("mcp." + server);
    },
  },
);

const NS_NAMES = new Set([
  "fleet", "vault", "host", "sandbox", "skill", "custom",
  "custom_admin", "action_admin", "config", "mcp_admin",
  "creds", "timer", "ui", "util",
]);

const toolsTarget = {
  call(tool: string, args: Record<string, unknown> = {}) {
    return bridgePost("/v1/call", { tool, args: args || {} });
  },
  search(query: string | Record<string, unknown> = "", namespace = "", limit = 15, includeInterfaces = false) {
    if (query && typeof query === "object") {
      const q = query as Record<string, unknown>;
      return bridgePost("/v1/search", {
        query: typeof q.query === "string" ? q.query : "",
        namespace: typeof q.namespace === "string" ? q.namespace : "",
        lang: "ts",
        limit: typeof q.limit === "number" ? q.limit : 15,
        include_interfaces: Boolean(q.include_interfaces),
      });
    }
    return bridgePost("/v1/search", { query, namespace, lang: "ts", limit, include_interfaces: includeInterfaces });
  },
  list(opts: { namespace?: string; limit?: number } = {}) {
    return toolsTarget.search("", opts?.namespace || "", opts?.limit ?? 40);
  },
  async namespaces() {
    const resp = await toolsTarget.search("", "", 1);
    return resp && typeof resp === "object" ? (resp.namespaces || {}) : {};
  },
  list_namespaces() {
    return toolsTarget.namespaces();
  },
  info(...names: (string | string[] | { names?: string[] })[]) {
    const flat: string[] = [];
    for (const item of names) {
      if (Array.isArray(item)) {
        for (const v of item) flat.push(String(v));
      } else if (item && typeof item === "object" && Array.isArray(item.names)) {
        for (const v of item.names) flat.push(String(v));
      } else {
        flat.push(String(item));
      }
    }
    return bridgePost("/v1/info", { names: flat, lang: "ts" });
  },
};

export const tools_search = toolsTarget.search;
export const tools_info = toolsTarget.info;

export const tools: any = new Proxy(toolsTarget, {
  get(target, prop, receiver) {
    if (typeof prop === "string" && prop in target) {
      return Reflect.get(target, prop, receiver);
    }
    if (typeof prop !== "string" || prop.startsWith("_")) {
      return undefined;
    }
    if (prop === "mcp") {
      return mcp;
    }
    if (NS_NAMES.has(prop)) {
      return makeNamespace(prop);
    }
    if (prop === "tools_search") {
      return toolsTarget.search;
    }
    if (prop === "tools_info") {
      return toolsTarget.info;
    }
    return (args: unknown = {}) =>
      bridgePost("/v1/call", callToolPayload(prop, args));
  },
});

export const session = {
  async get(key: string, fallback: unknown = undefined): Promise<any> {
    const resp = await bridgePost("/v1/session", { action: "get", key: String(key) });
    if (resp && typeof resp === "object" && resp.found) {
      return resp.value;
    }
    return fallback;
  },
  set(key: string, value: unknown) {
    return bridgePost("/v1/session", { action: "set", key: String(key), value });
  },
  delete(key: string) {
    return bridgePost("/v1/session", { action: "delete", key: String(key) });
  },
  async keys(): Promise<string[]> {
    const resp = await bridgePost("/v1/session", { action: "keys" });
    return Array.isArray(resp?.keys) ? resp.keys : [];
  },
};

export const fleet = makeNamespace("fleet");
export const vault = makeNamespace("vault");
export const host = makeNamespace("host");
export const sandbox = makeNamespace("sandbox");
export const skill = makeNamespace("skill");
export const custom = makeNamespace("custom");
export const custom_admin = makeNamespace("custom_admin");
export const action_admin = makeNamespace("action_admin");
export const config = makeNamespace("config");
export const mcp_admin = makeNamespace("mcp_admin");
export const creds = makeNamespace("creds");
export const timer = makeNamespace("timer");
export const ui = makeNamespace("ui");
export const util = makeNamespace("util");

export const ARGS: Record<string, any> = (() => {
  const argsPath = process.env.FLEET_CUSTOM_TOOL_ARGS_PATH;
  if (!argsPath) return {};
  try {
    const parsed = JSON.parse(fs.readFileSync(argsPath, "utf8"));
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
})();

export async function __writeResult(val: unknown): Promise<void> {
  const resPath = process.env.FLEET_CODE_RESULT_PATH;
  if (!resPath) return;
  const payload = JSON.stringify({
    has_result: val !== undefined,
    result: val === undefined ? null : val,
  });
  fs.writeFileSync(resPath, payload, "utf8");
}
`
