"use strict";

const rawStdoutWrite = process.stdout.write.bind(process.stdout);
const rawStderrWrite = process.stderr.write.bind(process.stderr);

function sendFrame(obj) {
  let line;
  try {
    line = JSON.stringify(obj) + "\n";
  } catch (err) {
    line = JSON.stringify({
      type: "log",
      level: "error",
      text: "[mcp_exec serializer fallback] " + String(err && err.message ? err.message : err),
    }) + "\n";
  }
  return rawStdoutWrite(line);
}

function formatLogArg(v) {
  if (typeof v === "string") return v;
  if (v instanceof Error) return v.stack || v.message || String(v);
  try {
    return JSON.stringify(v);
  } catch {
    return String(v);
  }
}

function emitLog(level, args) {
  const text = args.map(formatLogArg).join(" ");
  sendFrame({ type: "log", level, text });
}

console.log = (...args) => emitLog("log", args);
console.info = (...args) => emitLog("info", args);
console.warn = (...args) => emitLog("warn", args);
console.error = (...args) => emitLog("error", args);
console.debug = (...args) => emitLog("debug", args);

process.stdout.write = (chunk, encoding, cb) => {
  if (typeof encoding === "function") {
    cb = encoding;
    encoding = undefined;
  }
  const text = Buffer.isBuffer(chunk) ? chunk.toString(encoding || "utf8") : String(chunk);
  if (text.length > 0) {
    sendFrame({ type: "log", level: "stdout", text });
  }
  if (typeof cb === "function") cb();
  return true;
};

process.stderr.write = (chunk, encoding, cb) => {
  if (typeof encoding === "function") {
    cb = encoding;
    encoding = undefined;
  }
  const text = Buffer.isBuffer(chunk) ? chunk.toString(encoding || "utf8") : String(chunk);
  if (text.length > 0) {
    sendFrame({ type: "log", level: "stderr", text });
  }
  if (typeof cb === "function") cb();
  return true;
};

function assertSandboxPermissions() {
  const perm = process.permission;
  if (!perm || typeof perm.has !== "function") {
    throw new Error("Node --permission API is unavailable; refusing to execute");
  }
  const checks = [
    ["net", perm.has("net")],
    ["fs.read", perm.has("fs.read")],
    ["fs.write", perm.has("fs.write")],
    ["child", perm.has("child")],
  ];
  const bad = checks.filter(([, allowed]) => allowed !== false).map(([name, allowed]) => `${name}=${allowed}`);
  if (bad.length > 0) {
    throw new Error("Sandbox permission assertion failed: " + bad.join(", "));
  }
}

let nextRPCId = 1;
const pending = new Map();
let finished = false;

function serializeError(err) {
  if (!err || typeof err !== "object") {
    return { code: "", name: "Error", message: String(err) };
  }
  const code = err.code || (err.cause && err.cause.code) || "";
  const name = err.name || "Error";
  const message = err.message || String(err);
  return { code: String(code), name: String(name), message: String(message) };
}

function finish(ok, payload) {
  if (finished) return;
  finished = true;
  for (const [, entry] of pending) {
    entry.reject(new Error("mcp_exec terminated"));
  }
  pending.clear();
  const frame = ok
    ? { type: "done", ok: true, has_value: payload !== undefined, value: payload === undefined ? null : payload }
    : { type: "done", ok: false, error: serializeError(payload) };
  let encoded;
  try {
    encoded = JSON.stringify(frame, (_k, v) => (typeof v === "bigint" ? v.toString() : v)) + "\n";
  } catch (err) {
    encoded = JSON.stringify({
      type: "done",
      ok: false,
      error: serializeError(err),
    }) + "\n";
  }
  rawStdoutWrite(encoded, () => {
    process.exit(ok ? 0 : 1);
  });
}

process.on("uncaughtException", (err) => {
  finish(false, err);
});

process.on("unhandledRejection", (reason) => {
  finish(false, reason);
});

function rpc(op, params) {
  if (finished) {
    return Promise.reject(new Error("mcp_exec already finished"));
  }
  const id = nextRPCId++;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    sendFrame({ type: "rpc_req", id, op, params: params || {} });
  });
}

async function callMCPTool(server, tool, args) {
  const res = await rpc("call", { server, tool, args: args === undefined || args === null ? {} : args });
  if (res && typeof res.text === "string") {
    const trimmed = res.text.trim();
    if ((trimmed.startsWith("{") && trimmed.endsWith("}")) || (trimmed.startsWith("[") && trimmed.endsWith("]"))) {
      try {
        return JSON.parse(trimmed);
      } catch {
        return res.text;
      }
    }
    return res.text;
  }
  return res;
}

function createMCPProxy() {
  const rootMethods = {
    listServers: () => rpc("list-servers", {}),
    search: (query, opts) => rpc("search", { query: query == null ? "" : String(query), ...(opts || {}) }),
    describe: (server, tool) => rpc("describe", { server: String(server || ""), tool: String(tool || "") }),
    call: (server, tool, args) => callMCPTool(String(server || ""), String(tool || ""), args),
  };

  return new Proxy(rootMethods, {
    get(target, serverProp) {
      if (typeof serverProp === "symbol") return target[serverProp];
      if (Object.prototype.hasOwnProperty.call(target, serverProp)) {
        return target[serverProp];
      }
      if (serverProp === "then" || serverProp === "catch" || serverProp === "finally" || serverProp === "toJSON") {
        return undefined;
      }
      return new Proxy(
        {},
        {
          get(_srvTarget, toolProp) {
            if (typeof toolProp === "symbol") return undefined;
            if (toolProp === "then" || toolProp === "catch" || toolProp === "finally" || toolProp === "toJSON") {
              return undefined;
            }
            return (args) => callMCPTool(String(serverProp), String(toolProp), args);
          },
        }
      );
    },
  });
}

const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;

function compileUserCode(code) {
  try {
    return new AsyncFunction("mcp", "return (\n" + code + "\n)");
  } catch (err) {
    if (err instanceof SyntaxError) {
      return new AsyncFunction("mcp", code);
    }
    throw err;
  }
}

let started = false;
let stdinBuf = "";
process.stdin.setEncoding("utf8");

async function handleInit(msg) {
  if (started) return;
  started = true;
  try {
    assertSandboxPermissions();
    const mcp = createMCPProxy();
    const fn = compileUserCode(String(msg.code || ""));
    const result = await fn(mcp);
    finish(true, result);
  } catch (err) {
    finish(false, err);
  }
}

function handleRPCResp(msg) {
  const entry = pending.get(msg.id);
  if (!entry) return;
  pending.delete(msg.id);
  if (msg.ok) {
    entry.resolve(msg.result);
  } else {
    const err = new Error(msg.error || "MCP RPC error");
    entry.reject(err);
  }
}

process.stdin.on("data", (chunk) => {
  stdinBuf += chunk;
  let nl;
  while ((nl = stdinBuf.indexOf("\n")) >= 0) {
    const line = stdinBuf.slice(0, nl).trim();
    stdinBuf = stdinBuf.slice(nl + 1);
    if (!line) continue;
    let msg;
    try {
      msg = JSON.parse(line);
    } catch (err) {
      finish(false, err);
      return;
    }
    if (msg.type === "init") {
      void handleInit(msg);
    } else if (msg.type === "rpc_resp") {
      handleRPCResp(msg);
    }
  }
});

process.stdin.on("end", () => {
  if (!started) {
    finish(false, new Error("mcp_exec stdin closed before init payload"));
  }
});
