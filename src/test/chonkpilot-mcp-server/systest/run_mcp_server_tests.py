#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""chonkpilot-mcp-server 全量回归测试（Streamable HTTP MCP client）。

用法（默认输入全部**以本脚本位置为基准**解析成绝对路径 → 不带参数即可直接跑通）:
    python run_mcp_server_tests.py

默认输入（各项均可经同名参数覆盖；**传入的相对路径按当前工作目录**解析）:
    --server-exe  <repo>\\dist\\other\\chonkpilot-mcp-server.exe              被测产物
    --root        <repo>\\src\\initdata\\capability                        skills/prompts/resources 契约源（扁平）
    --tools-dir   <repo>\\src\\initdata\\capability\\tools                  **可选**：内核 `<cat>/*.tool.md`
                                                                         （D-71 后工具随插件投放，该目录
                                                                         通常不存在 = 无内核工具契约）
    --exec-dir    <server-exe 目录>\\capability\\executors                executor 产物（**已退役，见下**）

`--exec-dir` 默认 = **被测 exe 同目录**的 `capability/executors`（现行产物布局 =
exe 与 `capability/` 同级；不再假设固定的 repo/dist/other）。**2026-10-31（D-72）出厂
executor 已全部退场，build-mcp-server.ps1 不再产出该目录** → 目录不存在 = 「已退役」，
**不是错误**；契约中若仍有 `runtime: ../../executors/<exe>` 的旧工具，逐条 SKIP 并计数
（不静默假通过）。`runtime: builtin` 的契约无需任何产物。

换产物目录（如部署在别处）:
    python run_mcp_server_tests.py --server-exe=D:\\deploy\\chonkpilot-mcp-server.exe \\
                                   --exec-dir=D:\\deploy\\capability\\executors

**Server exe 缺失 / 契约根缺失 → 启动 server 前即报错退出**（不静默跳过、不用旧路径兜底），
并提示先构建：.\\build-mcp-server.ps1（或 .\\build-desktop.ps1）→ dist\\other\\

现行 CLI 契约（`chonkpilot-mcp-server/main.go:3-6,66-94`；spec 25-mcp-server §2）：
    `--http[=<addr>]`（裸 `--http` → 默认 `127.0.0.1:5700`；端点 `/mcp`）· `--stdio` ·
    `--service install|remove|run`（服务内部 = HTTP）。其它 flag：`-root` / `-timeout` / `-config`。
    **无 `--addr`（旧 flag）与 `--exec-dir`（`server/server.go:78` 已移除；executor 按契约文件
    所在目录相对解析 `server/executor.go resolveRuntime`）**。
    （脚本自身的 `--exec-dir` 仅用于**定位构建产物 exe**，不传给 server。）

自管理两个 server 实例：
    5702 默认配置；5703 自定义 --config（skip_dirs=["vendor"]）验证默认参数注入。
--root 提供 skills/prompts/resources（capability 根，扁平）；--tools-dir 提供内核 tools 契约（可选，
D-71 后通常为空）；
--exec-dir 提供**构建产物的 executor exe**（`capability/executors/`，扁平命名；D-72 后为空）。
脚本启动 server 前把三者合并到临时契约根（mcp-server 单根递归扫描四原语；tools/<cat>/*.tool.md 的
runtime 写 `../../executors/<exe>`，故 exe 合并到 `executors/` 才可解析）。
调用上下文：DSL 类工具（filesys_run / desktop_run / browser_run）需 `_meta.chonkpilot`
（`instance_id`/`work_dir`/`data_dir`，`server/server.go:63-69 CallContextMeta`），否则报
「缺少 instance」；本脚本 `tool_call(context=...)` 统一注入（等价 gateway 的注入路径）。
退出码: 0 = 无失败（含 SKIP / executor 已退役）；1 = 存在失败；2 = 输入缺失/参数错误。
"""
import argparse
import http.server
import json
import os
import pathlib
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent
REPO = ROOT.parents[3]  # systest → chonkpilot-mcp-server → test → src → chonkpilot
DIST_OTHER = REPO / "dist" / "other"  # build-mcp-server.ps1 / build-mcp-gateway.ps1 产物目录
DEFAULT_PORT = 5700  # `main.go:29 defaultAddr` = 127.0.0.1:5700（裸 --http / 服务形态默认端口）

# 默认输入：全部以**脚本位置**为基准解析成绝对路径（与 CWD 无关），故无参数直接运行即可跑通。
DEFAULT_SERVER_EXE = DIST_OTHER / "chonkpilot-mcp-server.exe"
DEFAULT_ROOT = REPO / "src" / "initdata" / "capability"
DEFAULT_TOOLS_DIR = REPO / "src" / "initdata" / "capability" / "tools"
# executor 产物目录（现行布局 = 被测 exe 同目录的 capability/executors）。2026-10-31（D-72）
# 出厂 executor 已全部退场 → 该目录可不存在（= 已退役，不是错误）；实际默认值随
# --server-exe 动态派生（见 _default_exec_dir）。
EXEC_DIR_SUBPATH = pathlib.Path("capability") / "executors"
DEFAULT_EXEC_DIR = DEFAULT_SERVER_EXE.parent / EXEC_DIR_SUBPATH
BUILD_HINT = "先执行 .\\build-mcp-server.ps1（或 .\\build-desktop.ps1）产出 dist/other\\，或用参数指向既有产物目录"

passed = failed = skipped = 0
failures = []


def _die(msg):
    """输入/参数不满足 → stderr 明确报错 + 退出码 2（不静默跳过、不用旧路径兜底）。"""
    print(f"错误: {msg}", file=sys.stderr)
    sys.exit(2)


def _default_exec_dir(server_exe):
    """默认 executor 产物目录 = 被测 exe 同目录的 `capability/executors`（现行布局，D-72 后可缺）。"""
    return pathlib.Path(server_exe).resolve().parent / EXEC_DIR_SUBPATH


def skip(name, reason):
    """显式记一条 SKIP（计入汇总，绝不静默假通过）。"""
    global skipped
    skipped += 1
    print(f"  SKIP  {name}: {reason}")


def call_context(work):
    """调用上下文（与 gateway 注入同构；`server/server.go:63-69 CallContextMeta`）。

    DSL 类工具（filesys_run / desktop_run / browser_run）缺它即报「缺少 instance」。
    """
    return {"instance_id": "l3-systest", "work_dir": work, "data_dir": work}


class SkipTest(Exception):
    """测试跳过（如需要管理员权限）。"""


def check(name, fn):
    global passed, failed, skipped
    try:
        fn()
        passed += 1
        print(f"  PASS  {name}")
    except SkipTest as e:
        skipped += 1
        print(f"  SKIP  {name}: {e}")
    except AssertionError as e:
        failed += 1
        failures.append(f"{name}: {e}")
        print(f"  FAIL  {name}: {e}")
    except Exception as e:  # noqa: BLE001
        failed += 1
        failures.append(f"{name}: {e!r}")
        print(f"  FAIL  {name}: {e!r}")


# ─── 极简 MCP Streamable HTTP client ─────────────────────

_rpc_id = 0


class MCPClient:
    def __init__(self, url):
        self.url = url
        self.session = None
        self.protocol = None

    def rpc(self, method, params=None):
        global _rpc_id
        _rpc_id += 1
        body = {"jsonrpc": "2.0", "id": _rpc_id, "method": method}
        if params is not None:
            body["params"] = params
        req = urllib.request.Request(
            self.url, data=json.dumps(body).encode("utf-8"),
            headers={"Content-Type": "application/json",
                     "Accept": "application/json, text/event-stream"})
        if self.session:
            req.add_header("mcp-session-id", self.session)
        resp = urllib.request.urlopen(req, timeout=90)
        if self.session is None:
            self.session = resp.headers.get("mcp-session-id")
        data = resp.read().decode("utf-8", "replace")
        if "text/event-stream" in resp.headers.get("Content-Type", ""):
            for line in data.splitlines():
                if line.startswith("data:"):
                    frame = json.loads(line[5:].strip())
                    # 跳过单向通知（notifications/*，无 id）；取与请求 id 匹配的响应
                    if frame.get("id") == _rpc_id or "result" in frame or "error" in frame:
                        return frame
            return None
        return json.loads(data)

    def notify(self, method, params=None):
        """单向通知（无 id）。"""
        body = {"jsonrpc": "2.0", "method": method}
        if params is not None:
            body["params"] = params
        req = urllib.request.Request(
            self.url, data=json.dumps(body).encode("utf-8"),
            headers={"Content-Type": "application/json",
                     "Accept": "application/json, text/event-stream"})
        if self.session:
            req.add_header("mcp-session-id", self.session)
        urllib.request.urlopen(req, timeout=90).read()

    def initialize(self):
        res = self.rpc("initialize", {"protocolVersion": "2025-03-26",
                                      "capabilities": {},
                                      "clientInfo": {"name": "ck-test", "version": "1.0"}})
        assert "result" in res, f"initialize failed: {res}"
        self.protocol = res["result"]["protocolVersion"]
        self.capabilities = res["result"].get("capabilities", {})
        self.notify("notifications/initialized")
        return res["result"]

    def call(self, method, params=None):
        res = self.rpc(method, params)
        assert "result" in res, f"{method} error: {res}"
        return res["result"]

    def tools_list(self):
        return self.call("tools/list").get("tools", [])

    def tool_call(self, name, arguments, context=None):
        """tools/call；context 非空 → 注入调用上下文 `_meta`（等价 gateway 注入路径）。"""
        params = {"name": name, "arguments": arguments}
        if context is not None:
            params["_meta"] = {"chonkpilot": context}
        return self.call("tools/call", params)

    def prompts_list(self):
        return self.call("prompts/list").get("prompts", [])

    def prompt_get(self, name, arguments=None):
        return self.call("prompts/get", {"name": name, "arguments": arguments or {}})

    def resources_list(self):
        return self.call("resources/list").get("resources", [])

    def resource_read(self, uri):
        return self.call("resources/read", {"uri": uri})

    def error_call(self, name, arguments=None):
        """期望 method 报错（JSON-RPC error），返回 error dict。"""
        global _rpc_id
        _rpc_id += 1
        body = {"jsonrpc": "2.0", "id": _rpc_id, "method": "tools/call",
                "params": {"name": name, "arguments": arguments or {}}}
        req = urllib.request.Request(
            self.url, data=json.dumps(body).encode("utf-8"),
            headers={"Content-Type": "application/json",
                     "Accept": "application/json, text/event-stream"})
        if self.session:
            req.add_header("mcp-session-id", self.session)
        resp = urllib.request.urlopen(req, timeout=90)
        data = resp.read().decode("utf-8", "replace")
        if "text/event-stream" in resp.headers.get("Content-Type", ""):
            for line in data.splitlines():
                if line.startswith("data:"):
                    return json.loads(line[5:].strip())
        return json.loads(data)

    def rpc_raw(self, method, params=None):
        """原始 JSON-RPC 请求，返回 (http_status, body_text)；HTTP 错误不抛异常。

        用途：断言「方法不受支持」——go-sdk 对未注册方法回 **HTTP 400** +
        body `JSON RPC not handled: "<method>" unsupported`（实测；本仓仅注册
        tools/prompts/resources 四原语，无 skills/*、tasks/* 方法）。
        """
        global _rpc_id
        _rpc_id += 1
        body = {"jsonrpc": "2.0", "id": _rpc_id, "method": method, "params": params or {}}
        req = urllib.request.Request(
            self.url, data=json.dumps(body).encode("utf-8"),
            headers={"Content-Type": "application/json",
                     "Accept": "application/json, text/event-stream"})
        if self.session:
            req.add_header("mcp-session-id", self.session)
        try:
            resp = urllib.request.urlopen(req, timeout=90)
            return resp.status, resp.read().decode("utf-8", "replace")
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode("utf-8", "replace")


# ─── 本地 HTTP echo server（fetch 测试） ─────────────────

class EchoHandler(http.server.BaseHTTPRequestHandler):
    def _send(self, code, body=b"ok"):
        data = body if isinstance(body, bytes) else body.encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == "/hello":
            self._send(200, "hello-mcp")
        else:
            self._send(404, "not-found")

    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(n).decode("utf-8", "replace")
        self._send(200, f"echo:{body}")

    def log_message(self, *a):  # 静默
        pass


# ─── 测试套件 ───────────────────────────────────────────

def _fwd(p):
    """DSL 句柄内路径：反斜杠 → 正斜杠（规避 DSL 引号串对 `\\n`/`\\t` 的转义歧义）。"""
    return str(p).replace("\\", "/")


def _query_out(work, name):
    """只读查询动作（READ/FIND/DIFF）经 `=> #"file"` 落盘的目标路径（绝对）。"""
    return os.path.join(work, name)


def _read_out(path):
    """读回查询动作落盘的文本（不存在/读失败 → 空串）。"""
    try:
        with open(path, "r", encoding="utf-8", newline="") as f:
            return f.read()
    except OSError:
        return ""


def suite_core(core, work):
    """core 工具面 + 四原语（prompts/resources）+ 能力声明 + 调用上下文。

    工具名 = 契约文件名（spec 25-mcp-server §3.1「原语名 = 文件名去后缀」）。现行工具面
    （2026-10-31）= **core 0**：`web_search` / `web_fetch` / `web_download` 已随 `web` 插件
    （chonkpilot-plugins/web）迁出主仓；`script_run` 迁为 task 插件 `task_run`；
    `desktop_run` / `browser_run` 为常驻插件；file 域 11 工具随 file 插件迁出 —— 均不在本 `tools_list` 面。
    """
    names = {t["name"] for t in core.tools_list()}
    expect = set()
    # 平铺单实例：单根扫描 → 全部工具在同一端点（多 category 不构成路由，spec 25 §7）
    assert names == expect, f"tools 集合不符：多 {names - expect} / 缺 {expect - names}"
    ctx = call_context(work)

    def t_capabilities():
        # 现行能力声明（实测）：logging + tools/prompts/resources 的 listChanged；
        # **无** resources.subscribe、**无** tasks、**无** extensions——
        # 依据 server/server.go:71-159 RegisterContracts 仅 AddTool/AddPrompt/AddResource。
        cap = core.capabilities
        # 2026-10-31：core 面无工具（web 工具随 web 插件）→ SDK 不注册 tools 能力；
        # 有工具时仍要求 tools.listChanged。
        if core.tools_list():
            assert cap.get("tools", {}).get("listChanged"), cap
        else:
            assert "tools" not in cap or cap["tools"].get("listChanged"), cap
        assert cap.get("prompts", {}).get("listChanged"), cap
        assert cap.get("resources", {}).get("listChanged"), cap
        assert "subscribe" not in cap.get("resources", {}), cap
        assert "tasks" not in cap, cap
        assert "extensions" not in cap, cap

    def t_skills_list():
        # skills 复用 prompt 通道，经 _meta.type 区分（spec 25 §3.1/§4.1/§7）：无 skills/list 方法
        # 集合 = skills/core/ 4 + skills/ux/ 15（来源 claude-ux/skills/）
        #      + skills/se/ 14 个需求工程 step 技能（供「新项目需求沟通员」agent 分步取用）。
        skills = {p["name"] for p in core.prompts_list() if (p.get("_meta") or {}).get("type") == "skill"}
        expect = {
            # skills/core/
            "agent-prompt-rule", "debug", "explore", "sandbox-escape", "platform-capability",
            # skills/ux/
            "accessibility-audit", "ai-slop-check", "component-extract", "design-system-extract",
            "discovery-questions", "frontend-aesthetic-direction", "generate-variations",
            "hierarchy-rhythm-review", "interaction-states-pass", "layout-discipline",
            "make-a-deck", "make-a-prototype", "make-tweakable", "polish-pass", "wireframe",
            # skills/se/（14 个需求工程 step 技能；名字沿用原编号文件名）
            "0.企业画像与现状分析", "1.管理对象与管理诉求", "2.外部交互点",
            "3.业务流程与角色 + 干系人分析", "4.生命周期", "5.可管理项", "6.权限矩阵",
            "7.配置项", "8.对外接口", "9.通用设计维度 + MECE检查",
            "10.数据模型与架构 + 验收标准", "11.非功能性需求", "12.总结与汇报",
            "术语与命名守门",
        }
        assert skills == expect, skills

    def t_skills_get():
        # 取 skill 正文 = prompts/get（skills 无独立方法）；未知名 → JSON-RPC error
        res = core.prompt_get("explore", {"goal": "了解结构"})
        txt = res["messages"][0]["content"]["text"]
        assert "探索项目" in txt, txt[:200]
        bad = core.rpc("prompts/get", {"name": "no_such", "arguments": {}})
        assert "error" in bad, bad

    def t_dir_list():
        # 2026-10-25（PLUGIN-SPLIT-1）：file 域 11 工具随 file 插件迁出主仓，主仓 core-mcp-server
        # 不再有 file 分派 → 本用例改由插件侧覆盖（chonkpilot-plugins/file）。
        raise SkipTest("file 域已随插件迁出主仓（D-70）")

    def t_write_read():
        raise SkipTest("file 域已随插件迁出主仓（D-70）")

    def t_grep():
        raise SkipTest("file 域已随插件迁出主仓（D-70）")

    def t_script_shell():
        # 2026-10-28（P2-3）：script_run 随 task 插件迁出主仓 → 执行面断言改由插件侧覆盖。
        raise SkipTest("script_run 已迁为 task 插件 task_run（P2-3）")

    def t_script_missing_runtime():
        raise SkipTest("script_run 已迁为 task 插件 task_run（P2-3）")

    def t_fetch():
        # 2026-10-31：web_fetch 随 web 插件迁出主仓（DeepSeek 抓取由插件实现）→ 本 server 无该工具。
        raise SkipTest("web_search / web_fetch / web_download 已随 web 插件迁出主仓")

    def t_unknown_tool():
        res = core.error_call("no_such_tool", {})
        assert "error" in res, res

    def t_prompts():
        names = {p["name"] for p in core.prompts_list()}
        assert "code_review" in names, names

    def t_prompt_render():
        res = core.prompt_get("code_review", {"path": "a.txt"})
        txt = res["messages"][0]["content"]["text"]
        assert "a.txt" in txt, txt

    def t_resources():
        uris = {r["uri"] for r in core.resources_list()}
        # v2（2026-10-14）：resource uri = 隐式派生 `mcp://chonkpilot/resources/<name>`（不再取 [meta].uri）
        assert "mcp://chonkpilot/resources/core-overview" in uris, uris

    def t_resource_read():
        res = core.resource_read("mcp://chonkpilot/resources/core-overview")
        txt = res["contents"][0]["text"]
        # 2026-10-22：core 概览已随 GATEWAY-2 L2 改为**文件域 11 工具**口径
        # （2026-10-28 P2-3：脚本执行已迁为 task 插件 `task_run`）
        assert "file_read" in txt and "task_run" in txt, txt

    def t_skills_in_prompts():
        # prompts/list 同表含 skills（_meta.type=skill；spec 25 §9）
        names = {p["name"] for p in core.prompts_list()}
        assert {"explore", "debug"} <= names, names

    def t_skill_prompt():
        res = core.prompt_get("explore", {"goal": "了解结构"})
        txt = res["messages"][0]["content"]["text"]
        assert "探索项目" in txt, txt

    def t_skill_resource():
        # 旧 `skill://explore` 资源已不存在（skills 走 prompt 通道，spec 25 §3.1/§7）→
        # 改为经 prompts/get 取 skill 正文并断言其应然内容（含工具面指引）
        res = core.prompt_get("explore", {"goal": "了解结构"})
        txt = res["messages"][0]["content"]["text"]
        assert "探索项目" in txt and "FIND" in txt, txt[:200]

    def t_task_param_ignored():
        # MCP tasks 不属 mcp-server 契约面（server.go:71-159 只注册四原语；capabilities 无 tasks）。
        # 2026-10-31：core 面已无工具（web 工具随 web 插件）→ tools/call 探针改由插件侧覆盖。
        assert "tasks" not in core.capabilities, core.capabilities
        raise SkipTest("core 面无工具（web 工具随 web 插件）")

    def t_tasks_list_unsupported():
        # 未注册方法 → HTTP 400 + `JSON RPC not handled: "tasks/list" unsupported`（实测）
        status, body = core.rpc_raw("tasks/list", {})
        assert status == 400 and "unsupported" in body, (status, body)

    def t_tasks_cancel_unsupported():
        status, body = core.rpc_raw("tasks/cancel", {"taskId": "x"})
        assert status == 400 and "unsupported" in body, (status, body)

    for fn in [t_capabilities, t_skills_list, t_skills_get,
               t_dir_list, t_write_read, t_grep, t_script_shell, t_script_missing_runtime,
               t_fetch, t_unknown_tool, t_prompts, t_prompt_render, t_resources,
               t_resource_read, t_skills_in_prompts, t_skill_prompt, t_skill_resource,
               t_task_param_ignored, t_tasks_list_unsupported, t_tasks_cancel_unsupported]:
        check(f"[core] {fn.__name__[2:]}", fn)


def suite_desktop(desk, work):
    """desktop / browser 分类（2026-10-22 起）：**不再注册 MCP 工具**。

    GATEWAY-2 L9/L10 把浏览器 / 桌面自动化改为常驻插件（UDS `browser.sock` / `desktop.sock`，
    端点 `start` / `stop` / `operation`）；2026-10-25（PLUGIN-SPLIT-1）file 域随插件迁出；
    2026-10-28（P2-3）`script_run` 迁为 task 插件 `task_run`；2026-10-31 web 工具随 `web` 插件
    迁出 → 本 server core 面已无工具。本套件改为**正向断言"未注册"**（原 `desktop_run` 断言已随契约删除）。
    """

    def t_tool_face_excludes_desktop_browser():
        tools = {t["name"]: t for t in desk.tools_list()}
        assert "desktop_run" not in tools and "browser_run" not in tools, sorted(tools)
        cats = {(t.get("_meta") or {}).get("category") for t in tools.values()}
        assert "desktop" not in cats and "browser" not in cats, cats

    for fn in [t_tool_face_excludes_desktop_browser]:
        check(f"[desktop] {fn.__name__[2:]}", fn)


def suite_defaults_injection(defaults_core, work):
    """自定义 `--config` 装载（`defaults.skip_dirs=["vendor"]`）。

    2026-10-22 口径变更：`skip_dirs` 原为 `filesys_run` 的 FIND **脚本选项**；GATEWAY-2 L2 把
    文件域拆成独立工具后，`file_find` 契约**没有 skip_dirs 参数**。
    2026-10-25（PLUGIN-SPLIT-1）：file 域随插件迁出主仓 → 本套件只验证**自定义 config 能被
    装载**（用四原语 prompts 探针；web 工具已于 2026-10-31 随 web 插件迁出，不再作探针）。
    """
    os.makedirs(os.path.join(work, "vendor"), exist_ok=True)
    with open(os.path.join(work, "vendor", "dep.txt"), "w", encoding="utf-8") as f:
        f.write("SENTINEL_DEFAULT\n")
    with open(os.path.join(work, "ok.txt"), "w", encoding="utf-8") as f:
        f.write("SENTINEL_DEFAULT\n")

    def t_custom_config_probe():
        # 探针改为 prompts（四原语之一）：证明自定义 --config 装载后契约根仍正常注册。
        names = {p["name"] for p in defaults_core.prompts_list()}
        assert "code_review" in names, names

    for fn in [t_custom_config_probe]:
        check(f"[defaults] {fn.__name__[2:]}", fn)


def suite_service(server_exe):
    """Windows service 全流程（install → start → 验证端口 → stop → remove）。
    非管理员环境自动 SKIP。

    注：`sc.exe` 的错误文本为**本机 ANSI（GBK）**，而 server 自身日志为 UTF-8 →
    一律 `encoding="utf-8", errors="replace"` 解码（否则 reader 线程 UnicodeDecodeError，
    stdout/stderr 变 None），SKIP 判定关键词 `OpenSCManager`（ASCII）不受影响。
    """

    def t_service_flow():
        p = subprocess.run([server_exe, "--service", "install"], capture_output=True,
                           text=True, encoding="utf-8", errors="replace")
        if p.returncode != 0:
            out = (p.stdout or "") + (p.stderr or "")
            if "Access is denied" in out or "OpenSCManager" in out:
                raise SkipTest("需要管理员权限（sc create 被拒），跳过 service 全流程")
            raise AssertionError(f"install failed: {out}")
        try:
            s = subprocess.run(["sc", "start", "chonkpilot-mcp-server"], capture_output=True,
                               text=True, encoding="utf-8", errors="replace", timeout=30)
            assert "RUNNING" in s.stdout, s.stdout
            time.sleep(2)
            # 服务已起 → 5700 端口可用（服务用默认配置，端点 /mcp）
            c = MCPClient(f"http://127.0.0.1:{DEFAULT_PORT}/mcp")
            c.initialize()
            names = {t["name"] for t in c.tools_list()}
            # G-72（2026-10-31）：DSL 退役 + file 工具随 file 插件迁出 → 本 server 不再有
            # `filesys_run` 等旧工具；保留「旧名不得回流」的回归保护（不再硬要求某个工具存在）。
            assert not ({"dsl_run", "filesys_run", "browser_run", "desktop_run"} & names), names
        finally:
            subprocess.run(["sc", "stop", "chonkpilot-mcp-server"], capture_output=True,
                           text=True, encoding="utf-8", errors="replace", timeout=30)
            subprocess.run([server_exe, "--service", "remove"], capture_output=True,
                           text=True, encoding="utf-8", errors="replace")

    check("[service] install/start/verify/stop/remove", t_service_flow)


def _wait_port(port, timeout=30):
    """等 TCP 端口可连（server 已监听）。"""
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=1.0):
                return True
        except OSError:
            time.sleep(0.3)
    return False


def _spawn_server(exe, argv, tag):
    """启动 server 子进程（stdout/stderr 落临时日志，供失败时定位：如 CLI flag 变更）。"""
    log = tempfile.NamedTemporaryFile("w+", suffix=".log", delete=False, encoding="utf-8")
    p = subprocess.Popen([exe, *argv], stdout=log, stderr=subprocess.STDOUT)
    return p, log.name, tag


def _require_alive(entry):
    """server 提前退出 → 抛出（附日志尾部，便于定位 flag/契约不符）。"""
    p, log_path, tag = entry
    if p.poll() is None:
        return
    try:
        with open(log_path, encoding="utf-8", errors="replace") as f:
            tail = f.read()[-500:]
    except OSError:
        tail = "(日志不可读)"
    raise AssertionError(f"server {tag} 已退出（exit={p.returncode}）：{tail}")


def _runtime_of(tool_md):
    """读 .tool.md 的 `runtime:` 行（缺省 → ""；`builtin` 表示进程内 handler，无 exe）。"""
    try:
        with open(tool_md, encoding="utf-8") as f:
            for line in f:
                s = line.strip()
                if s.startswith("runtime:"):
                    return s.split(":", 1)[1].strip().strip('"').strip("'")
    except OSError:
        return ""
    return ""


def main():
    global echo_port
    ap = argparse.ArgumentParser()
    ap.add_argument("--server-exe", default=str(DEFAULT_SERVER_EXE),
                    help=f"被测 server exe（默认 {DEFAULT_SERVER_EXE}）")
    ap.add_argument("--root", default=str(DEFAULT_ROOT),
                    help=f"契约根（knowledge：skills/prompts/resources）（默认 {DEFAULT_ROOT}）")
    ap.add_argument("--tools-dir", default=str(DEFAULT_TOOLS_DIR),
                    help=f"可选：内核 tools 契约目录（<cat>/*.tool.md）。目录不存在 = 无内核工具契约"
                         f"（D-71 起工具随插件投放，内核 capability 根已无 tools/）。默认 {DEFAULT_TOOLS_DIR}")
    ap.add_argument("--exec-dir", default=None,
                    help="执行器产物目录（默认 = <server-exe 目录>/capability/executors；"
                         "D-72 后出厂不再产出，目录不存在 = 已退役，不报错）")
    args = ap.parse_args()
    if not args.exec_dir:
        args.exec_dir = str(_default_exec_dir(args.server_exe))

    # 输入预检（起 server 前 fail-fast）：**真缺的构建产物**明确报错，不静默跳过、不用旧路径兜底。
    # executor 目录是例外：D-72（2026-10-31）出厂 executor 已全部退场，目录不存在属**已退役**。
    if not os.path.isfile(args.server_exe):
        _die(f"未找到被测 server exe：{args.server_exe}（--server-exe）\n       {BUILD_HINT}")
    if not os.path.isdir(args.root):
        _die(f"未找到契约根：{args.root}（--root）\n       {BUILD_HINT}")
    # 内核 tools 契约（可选）：D-71（2026-10-26）起工具随插件投放
    # （`capability/plugins/<id>/tools/`，由插件进程内 MCP server 注册，内核扫描跳过该子树），
    # 内核 capability 根已无 `tools/`。目录不存在 = 无内核工具契约（本套件工具面用例已 SKIP）。
    tools_dir_ok = bool(args.tools_dir) and os.path.isdir(args.tools_dir)
    if not tools_dir_ok:
        print(f"提示: 内核 tools 契约目录不存在（{args.tools_dir}）—— D-71 起工具随插件投放，"
              "内核面已无工具契约（不是错误）")
    for prim in ("skills", "prompts", "resources"):
        if not os.path.isdir(os.path.join(args.root, prim)):
            _die(f"契约根缺少 {prim}/ 目录：{os.path.join(args.root, prim)}（--root）")
    cat_dirs = ([c for c in sorted(os.listdir(args.tools_dir))
                 if os.path.isdir(os.path.join(args.tools_dir, c))]
                if tools_dir_ok else [])
    # executor 目录：存在才合并；不存在 = 已退役（不是错误，也不用报错退出码）。
    exec_dir_ok = os.path.isdir(args.exec_dir)
    exe_names = ([fn for fn in os.listdir(args.exec_dir) if fn.lower().endswith(".exe")]
                 if exec_dir_ok else [])
    if not exec_dir_ok:
        print(f"提示: executor 产物目录不存在（{args.exec_dir}）—— D-72（2026-10-31）出厂 executor "
              "已全部退场，不再要求该目录")

    # 前置判据（2026-10-22 起）= **按契约 runtime 逐条解析**，不再假设「一分类一 exe」：
    #   - `runtime: builtin`（server / meta 域，进程内 handler）→ 无需产物；
    #   - `runtime: ../../executors/<exe>` → 产物在 --exec-dir；**缺产物 → 该工具 SKIP 并计数**
    #     （executor 已退役，契约若残留旧 runtime 不得静默假通过）；
    #   - `runtime: ../../../mcps/<组>/<exe>`（codegraph / vfts）→ 产物在 <产品根>/mcps/，仍按缺失报错。
    # 解析基准 = 现行部署布局 `<exeDir>/capability/tools/<cat>/`（exe 与 capability/ 同级）。
    dist_root = pathlib.Path(args.server_exe).resolve().parent
    # mcps/<组>/<exe>（codegraph / vfts 引擎）：先按 exe 同级产品根解析；扁平发行根 dist/ 作回落。
    dist_roots = []
    for cand in (dist_root, REPO / "dist"):
        if cand not in dist_roots:
            dist_roots.append(cand)
    external = {}  # rel（<dist> 相对路径）→ 实际源文件绝对路径
    missing = []
    retired_exec = []  # 仍声明 executor runtime、但产物已退役/缺失的契约（→ SKIP 并计数）
    for cat in cat_dirs:
        cdir = os.path.join(args.tools_dir, cat)
        for fn in sorted(os.listdir(cdir)):
            if not fn.endswith(".tool.md"):
                continue
            rt = _runtime_of(os.path.join(cdir, fn))
            if not rt or rt == "builtin":
                continue
            rt_norm = rt.replace("\\", "/")
            if "/executors/" in rt_norm or rt_norm.startswith("executors/"):
                # 旧 executor runtime（`../../executors/<exe>`）：出厂已退役，缺产物只 SKIP。
                exe_name = os.path.basename(rt_norm)
                if not (exec_dir_ok and os.path.isfile(os.path.join(args.exec_dir, exe_name))):
                    retired_exec.append((f"{cat}/{fn}", rt))
                continue
            rel = os.path.relpath(os.path.normpath(
                os.path.join(str(dist_root), "capability", "tools", cat, rt)), str(dist_root))
            hit = None
            for cand in dist_roots:
                p = cand / rel
                if p.is_file():
                    hit = p
                    break
            if hit is None:
                missing.append(rel)
                continue
            if not rel.replace("\\", "/").startswith("capability" + "/"):
                external[rel] = str(hit)
    if missing:
        _die("契约 runtime 指向的产物缺失：\n       " + "\n       ".join(sorted(missing)) + f"\n       {BUILD_HINT}")
    print(f"被测 server: {args.server_exe}")
    print(f"契约源: --root={args.root}"
          f"{' + --tools-dir=' + args.tools_dir if tools_dir_ok else '（无内核 tools/）'}"
          f"；executor 产物: {args.exec_dir}"
          f"{'' if exec_dir_ok else '（已退役/不存在）'}")
    # executor 退役的契约：逐条显式 SKIP + 计数（汇总里可见，绝不静默假通过）。
    if retired_exec:
        print(f"警告: 契约中仍有 {len(retired_exec)} 项声明 executor runtime，但出厂 executor 已退役（D-72）：")
        for name, rt in retired_exec:
            print(f"  - {name}（runtime: {rt}）")
        print(f"{len(retired_exec)} 项 SKIP：executor 已退役")
    for name, _rt in retired_exec:
        skip(f"[contract] {name}", "executor 已退役（D-72）：契约 runtime 无对应产物")

    # 本地 echo server
    echo = http.server.ThreadingHTTPServer(("127.0.0.1", 0), EchoHandler)
    echo_port = echo.server_address[1]
    threading.Thread(target=echo.serve_forever, daemon=True).start()

    # 临时部署根：`<work>/capability/{skills,prompts,resources,tools,executors}` +
    # `<work>/mcps/...`（codegraph / vfts 的 runtime `../../../mcps/<组>/<exe>` 需同构可解析）。
    work_root = tempfile.mkdtemp(prefix="ck-contracts-")
    tmp_root = os.path.join(work_root, "capability")
    os.makedirs(tmp_root, exist_ok=True)
    for prim in ("skills", "prompts", "resources"):
        shutil.copytree(os.path.join(args.root, prim), os.path.join(tmp_root, prim))
    if tools_dir_ok:
        shutil.copytree(args.tools_dir, os.path.join(tmp_root, "tools"))
    os.makedirs(os.path.join(tmp_root, "executors"), exist_ok=True)
    n_exe = 0
    for fn in exe_names:
        shutil.copy2(os.path.join(args.exec_dir, fn), os.path.join(tmp_root, "executors", fn))
        n_exe += 1
    for rel, src in sorted(external.items()):
        dst = os.path.join(work_root, rel)
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.copy2(src, dst)
    merged_root = tmp_root
    cfg_path = None

    servers = []
    try:
        # 默认 server（5702）：--http 带值形态（main.go:31-46 optionalString，`--http=<addr>`）
        servers.append(_spawn_server(args.server_exe,
                                     ["--http=127.0.0.1:5702", f"--root={merged_root}"], "5702"))
        # 自定义 config server（5703）：skip_dirs 注入 vendor
        cfg = {"defaults": {"skip_dirs": ["vendor"]}}
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8") as f:
            json.dump(cfg, f)
            cfg_path = f.name
        servers.append(_spawn_server(args.server_exe,
                                     ["--http=127.0.0.1:5703", f"--root={merged_root}",
                                      f"--config={cfg_path}"], "5703"))
        for entry in servers:
            if not _wait_port(int(entry[2])):
                _require_alive(entry)
                raise AssertionError(f"server {entry[2]} 端口 30s 未就绪")
            _require_alive(entry)

        # 平铺单实例：core/desktop/browser 契约都在同一根端点（四原语全平铺；端点 /mcp）
        core = MCPClient("http://127.0.0.1:5702/mcp")
        desk = MCPClient("http://127.0.0.1:5702/mcp")
        dcore = MCPClient("http://127.0.0.1:5703/mcp")

        with tempfile.TemporaryDirectory(prefix="ck-mcp-") as work:
            # 夹具：seed.txt 供「目录/内容检索」用例（先于写用例，避免顺序耦合）
            with open(os.path.join(work, "seed.txt"), "w", encoding="utf-8") as f:
                f.write("hello 中文\nworld\n")
            core.initialize()
            desk.initialize()
            dcore.initialize()
            suite_core(core, work)
            suite_desktop(desk, work)
            suite_defaults_injection(dcore, work)

    finally:
        for entry in servers:
            entry[0].terminate()
        echo.shutdown()
        if work_root:
            shutil.rmtree(work_root, ignore_errors=True)
        if cfg_path and os.path.exists(cfg_path):
            os.remove(cfg_path)
        for entry in servers:
            try:
                os.remove(entry[1])
            except OSError:
                pass

    # service 用例独立于脚本自管 server（服务用默认 5700 端口）
    suite_service(args.server_exe)

    print(f"\n汇总: {passed} 通过 / {failed} 失败 / {skipped} 跳过")
    if failed:
        print("失败明细:")
        for f in failures:
            print(f"  - {f}")
        sys.exit(1)


if __name__ == "__main__":
    main()
