# -*- coding: utf-8 -*-
"""DOM 快照 / 变动断言（B7）：每次操作前后各取一次 DOM 快照并比较投影。

设计口径（稳定、廉价、可读）：

* 文本层：``body.innerText``（规整空白；时钟/日期/长数字/长十六进制串归一，降低计时器抖动误报）；
* 骨架层：``data-testid`` / button / a / input / role / ``*active*`` / ``*selected*`` / ``*tab*``
  节点的 ``tag|id|class|testid|aria-selected|aria-expanded|aria-pressed|data-active|data-expanded``；
* 规模层：节点总数（结构性增删的粗信号）。

用法（新增 / 编辑 / 删除 / 发送 / 切换 / 打开窗口都适用）::

    env.snap()                       # 操作前：建立基线（存页面 window.__e2eProj）
    ...perform operation...
    env.snap_diff("新增后 DOM 变化")   # 断言变化（失败 = 操作没有落到 DOM）
    env.snap_diff("无变化", expect_change=False)  # 幂等/无效操作断言不变
    env.snap_run("编辑后 DOM 变化", lambda: env.js(...))  # 便捷封装
"""

# 页面内投影函数（纯 JS 表达式；作为字符串插入宿主 eval，不做任何 Python 格式化）。
JS_PROJ = r"""
() => {
  const normText = (s) => String(s || "")
    .replace(/\s+/g, " ")
    .replace(/\d{2}:\d{2}(:\d{2})?/g, "T")
    .replace(/\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2})?/g, "TS")
    .replace(/[0-9a-f]{16,}/gi, "ID")
    .replace(/\d{5,}/g, "N");
  const skel = (el) => [el.tagName, el.id || "", String(el.className || "").slice(0, 60),
    el.getAttribute("data-testid") || "", el.getAttribute("aria-selected") || "",
    el.getAttribute("aria-expanded") || "", el.getAttribute("aria-pressed") || "",
    el.getAttribute("data-active") || "", el.getAttribute("data-expanded") || ""].join("|");
  const SEL = '[data-testid],button,a,input,select,textarea,[role],[class*="active"],[class*="selected"],[class*="tab"],[class*="open"]';
  const nodes = Array.from(document.querySelectorAll(SEL)).slice(0, 800).map(skel);
  const text = normText(document.body ? document.body.innerText : "").slice(0, 20000);
  return JSON.stringify({ t: text, n: document.querySelectorAll("*").length, s: nodes });
}
"""


def js_begin():
    """返回「建立基线」的 JS（结果：{baseline:true, nodes, text_len}）。"""
    return (
        "(() => {\n"
        "  const proj = " + JS_PROJ + ";\n"
        "  window.__e2eProj = proj();\n"
        "  const o = JSON.parse(window.__e2eProj);\n"
        "  return JSON.stringify({baseline: true, nodes: o.n, text_len: o.t.length});\n"
        "})()"
    )


def js_diff():
    """返回「与基线比较并刷新基线」的 JS。

    结果：``{changed, text_delta, nodes_delta, added_n, removed_n, added, removed}``；
    无基线 → ``{baseline:false, changed:false, reason:"no-baseline"}``。
    """
    return (
        "(() => {\n"
        "  const proj = " + JS_PROJ + ";\n"
        '  const norm = (s) => String(s || "").replace(/\\s+/g, " ").trim();\n'
        "  const flat = (o) => new Set((o.s || []).map((x) => norm(x)));\n"
        "  const cur = JSON.parse(proj());\n"
        "  const prevRaw = window.__e2eProj;\n"
        "  window.__e2eProj = JSON.stringify(cur);\n"
        "  if (prevRaw === undefined || prevRaw === null) {\n"
        '    return JSON.stringify({baseline: false, changed: false, reason: "no-baseline"});\n'
        "  }\n"
        "  const prev = JSON.parse(prevRaw);\n"
        "  const ps = flat(prev), cs = flat(cur);\n"
        "  const added = [...cs].filter((x) => !ps.has(x));\n"
        "  const removed = [...ps].filter((x) => !cs.has(x));\n"
        "  return JSON.stringify({\n"
        "    baseline: false,\n"
        "    changed: prev.t !== cur.t || prev.n !== cur.n || added.length > 0 || removed.length > 0,\n"
        "    text_delta: cur.t.length - prev.t.length,\n"
        "    nodes_delta: cur.n - prev.n,\n"
        "    added_n: added.length,\n"
        "    removed_n: removed.length,\n"
        "    added: added.slice(0, 8),\n"
        "    removed: removed.slice(0, 8),\n"
        "  });\n"
        "})()"
    )