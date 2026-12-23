package codemode

const pythonShimSource = `import ast
import concurrent.futures
import http.client
import json
import os
import socket
import sys
import traceback
import urllib.error
import urllib.request

class ToolError(Exception):
    def __init__(self, message, code="tool_error", approval_id="", approval_url="", note=""):
        super().__init__(message)
        self.code = code
        self.approval_id = approval_id
        self.approval_url = approval_url
        self.note = note

_NO_PROXY_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

class _UnixHTTPConnection(http.client.HTTPConnection):
    def __init__(self, sock_path, timeout=660):
        super().__init__("localhost", timeout=timeout)
        self._sock_path = sock_path
    def connect(self):
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._sock_path)
        self.sock = sock

def _bridge_post(path, payload):
    sock_path = os.environ.get("FLEET_TOOL_BRIDGE_SOCKET", "")
    base = os.environ["FLEET_TOOL_BRIDGE_URL"].rstrip("/")
    tok = os.environ["FLEET_TOOL_BRIDGE_TOKEN"]
    body = json.dumps(payload).encode("utf-8")
    headers = {"Content-Type": "application/json", "Authorization": "Bearer " + tok}
    if sock_path:
        conn = _UnixHTTPConnection(sock_path, timeout=660)
        try:
            conn.request("POST", path, body=body, headers=headers)
            resp = conn.getresponse()
            raw = resp.read().decode("utf-8", errors="replace")
            status = resp.status
        finally:
            conn.close()
        if status >= 400:
            try:
                obj = json.loads(raw)
            except Exception:
                raise ToolError(raw or f"HTTP {status}", code=f"http_{status}") from None
            raise ToolError(
                obj.get("error") or f"HTTP {status}",
                code=obj.get("code") or f"http_{status}",
                approval_id=obj.get("approval_id") or "",
                approval_url=obj.get("approval_url") or "",
                note=obj.get("note") or "",
            ) from None
        data = json.loads(raw)
    else:
        req = urllib.request.Request(
            base + path,
            data=body,
            headers=headers,
            method="POST",
        )
        try:
            with _NO_PROXY_OPENER.open(req, timeout=660) as resp:
                data = json.loads(resp.read().decode("utf-8"))
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8", errors="replace")
            try:
                obj = json.loads(raw)
            except Exception:
                raise ToolError(raw or str(exc), code=f"http_{exc.code}") from None
            raise ToolError(
                obj.get("error") or str(exc),
                code=obj.get("code") or f"http_{exc.code}",
                approval_id=obj.get("approval_id") or "",
                approval_url=obj.get("approval_url") or "",
                note=obj.get("note") or "",
            ) from None
    if not data.get("ok"):
        raise ToolError(
            data.get("error") or "tool call failed",
            code=data.get("code") or "tool_error",
            approval_id=data.get("approval_id") or "",
            approval_url=data.get("approval_url") or "",
            note=data.get("note") or "",
        )
    return data.get("result")

class _ToolCallable:
    def __init__(self, tool_name):
        self._tool_name = tool_name
    def __call__(self, *args, **kwargs):
        call_args = dict(kwargs)
        if args:
            if len(args) == 1 and isinstance(args[0], dict):
                merged = dict(args[0])
                merged.update(call_args)
                call_args = merged
            else:
                raise TypeError(f"{self._tool_name} expects keyword args or one dict")
        return _bridge_post("/v1/call", {"tool": self._tool_name, "args": call_args})

class _PackProxy:
    def __init__(self, prefix):
        self._prefix = prefix
    def __getattr__(self, name):
        if name.startswith("_"):
            raise AttributeError(name)
        return _ToolCallable(f"{self._prefix}.{name}")
    def __getitem__(self, name):
        return _ToolCallable(f"{self._prefix}.{name}")

class _ToolsAPI:
    def __getattr__(self, pack):
        if pack.startswith("_"):
            raise AttributeError(pack)
        return _PackProxy(pack)
    def __getitem__(self, pack):
        return _PackProxy(pack)
    def call(self, tool_name, args=None, **kwargs):
        payload = dict(args) if isinstance(args, dict) else {}
        payload.update(kwargs)
        return _bridge_post("/v1/call", {"tool": tool_name, "args": payload})
    def search(self, query="", namespace="", limit=15):
        return _bridge_post("/v1/search", {"query": query, "namespace": namespace, "lang": "python", "limit": limit})
    def info(self, *names):
        flat = []
        for item in names:
            if isinstance(item, (list, tuple)):
                flat.extend(str(x) for x in item)
            else:
                flat.append(str(item))
        return _bridge_post("/v1/info", {"names": flat, "lang": "python"})
    def parallel(self, *calls):
        if len(calls) == 1 and isinstance(calls[0], (list, tuple)):
            items = list(calls[0])
        else:
            items = list(calls)
        def _run_one(item):
            if callable(item):
                return item()
            if isinstance(item, (list, tuple)) and len(item) >= 1:
                name = item[0]
                arg = item[1] if len(item) > 1 and isinstance(item[1], dict) else {}
                return _bridge_post("/v1/call", {"tool": name, "args": arg})
            raise TypeError("parallel expects callables or (tool_name, args_dict) tuples")
        with concurrent.futures.ThreadPoolExecutor(max_workers=min(8, max(1, len(items)))) as ex:
            return list(ex.map(_run_one, items))

class _SkillsAPI:
    def read(self, slug, file=""):
        return _bridge_post("/v1/skills/read", {"slug": slug, "file": file})

def fetch(url, method="GET", headers=None, body="", pack=""):
    return _bridge_post("/v1/fetch", {
        "url": url,
        "method": method,
        "headers": headers or {},
        "body": body if isinstance(body, str) else json.dumps(body),
        "pack": pack,
    })

tools = _ToolsAPI()
skills = _SkillsAPI()
ARGS = {}
if os.environ.get("FLEET_CUSTOM_TOOL_ARGS_PATH"):
    try:
        with open(os.environ["FLEET_CUSTOM_TOOL_ARGS_PATH"], "r", encoding="utf-8") as _af:
            ARGS = json.load(_af)
    except Exception:
        ARGS = {}

RESULT = None
_ns = {
    "__name__": "__main__",
    "ToolError": ToolError,
    "tools": tools,
    "skills": skills,
    "fetch": fetch,
    "ARGS": ARGS,
    "RESULT": None,
}
# Common aliases matching legacy Fleet Code Mode namespaces
for _k in ("fleet", "vault", "memory", "events", "op", "policy", "grant", "host", "sandbox", "ui", "timer", "util", "custom", "mcp"):
    _ns[_k] = _PackProxy(_k)

_user_path = os.environ["FLEET_USER_SCRIPT_PATH"]
with open(_user_path, "r", encoding="utf-8") as _uf:
    _src = _uf.read()

try:
    _tree = ast.parse(_src, filename=_user_path, mode="exec")
    _tail_expr = None
    if _tree.body and isinstance(_tree.body[-1], ast.Expr):
        _tail_expr = ast.Expression(_tree.body.pop().value)
    exec(compile(_tree, _user_path, "exec"), _ns)
    if _tail_expr is not None:
        _val = eval(compile(_tail_expr, _user_path, "eval"), _ns)
        if _val is not None:
            _ns["RESULT"] = _val
    _res_path = os.environ.get("FLEET_CODE_RESULT_PATH")
    if _res_path and _ns.get("RESULT") is not None:
        with open(_res_path, "w", encoding="utf-8") as _rf:
            json.dump(_ns["RESULT"], _rf, default=str)
except Exception:
    traceback.print_exc()
    sys.exit(1)
`

const tsShimSource = `import fs from "node:fs";

export class ToolError extends Error {
  code: string;
  approval_id: string;
  approval_url: string;
  note: string;
  constructor(message: string, code = "tool_error", approval_id = "", approval_url = "", note = "") {
    super(message);
    this.name = "ToolError";
    this.code = code;
    this.approval_id = approval_id;
    this.approval_url = approval_url;
    this.note = note;
  }
}

async function bridgePost(path: string, payload: unknown): Promise<any> {
  const base = (process.env.FLEET_TOOL_BRIDGE_URL || "").replace(/\/+$/, "");
  const tok = process.env.FLEET_TOOL_BRIDGE_TOKEN || "";
  const sock = process.env.FLEET_TOOL_BRIDGE_SOCKET || "";
  const resp = await fetch(base + path, {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: "Bearer " + tok },
    body: JSON.stringify(payload),
    proxy: "",
    ...(sock ? { unix: sock } : {}),
  } as RequestInit);
  const data: any = await resp.json().catch(() => ({ ok: false, error: "invalid bridge JSON" }));
  if (!resp.ok || !data?.ok) {
    throw new ToolError(
      String(data?.error || resp.statusText || "tool call failed"),
      String(data?.code || "http_" + resp.status),
      String(data?.approval_id || ""),
      String(data?.approval_url || ""),
      String(data?.note || ""),
    );
  }
  return data.result;
}

function makePackProxy(prefix: string): any {
  return new Proxy({}, {
    get(_target, prop) {
      if (typeof prop !== "string") return undefined;
      const toolName = prefix + "." + prop;
      return (args: Record<string, unknown> = {}) => bridgePost("/v1/call", { tool: toolName, args });
    },
  });
}

export const tools: any = new Proxy({
  call: (tool: string, args: Record<string, unknown> = {}) => bridgePost("/v1/call", { tool, args }),
  search: (opts: { query?: string; namespace?: string; limit?: number } = {}) =>
    bridgePost("/v1/search", { query: opts.query || "", namespace: opts.namespace || "", lang: "ts", limit: opts.limit || 15 }),
  info: (...names: (string | string[])[]) =>
    bridgePost("/v1/info", { names: names.flat(), lang: "ts" }),
  parallel: (items: Promise<any>[]) => Promise.all(items),
}, {
  get(target: any, prop) {
    if (prop in target) return target[prop];
    if (typeof prop !== "string") return undefined;
    return makePackProxy(prop);
  },
});

export const skills = {
  read: (slug: string, file = "") => bridgePost("/v1/skills/read", { slug, file }),
};

export const ctxFetch = (url: string, opts: { method?: string; headers?: Record<string, string>; body?: unknown; pack?: string } = {}) =>
  bridgePost("/v1/fetch", {
    url,
    method: opts.method || "GET",
    headers: opts.headers || {},
    body: typeof opts.body === "string" ? opts.body : opts.body !== undefined ? JSON.stringify(opts.body) : "",
    pack: opts.pack || "",
  });

export const fleet = makePackProxy("fleet");
export const vault = makePackProxy("vault");
export const memory = makePackProxy("memory");
export const events = makePackProxy("events");
export const op = makePackProxy("op");
export const policy = makePackProxy("policy");
export const grant = makePackProxy("grant");
export const host = makePackProxy("host");
export const sandbox = makePackProxy("sandbox");
export const ui = makePackProxy("ui");
export const timer = makePackProxy("timer");
export const util = makePackProxy("util");
export const custom = makePackProxy("custom");
export const mcp = makePackProxy("mcp");

export const ARGS: Record<string, any> = (() => {
  const p = process.env.FLEET_CUSTOM_TOOL_ARGS_PATH;
  if (!p) return {};
  try { return JSON.parse(fs.readFileSync(p, "utf8")); } catch { return {}; }
})();

export async function __writeResult(val: unknown): Promise<void> {
  const p = process.env.FLEET_CODE_RESULT_PATH;
  if (!p || val === undefined) return;
  fs.writeFileSync(p, JSON.stringify(val), "utf8");
}
`
