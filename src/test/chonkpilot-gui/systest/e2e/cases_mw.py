# -*- coding: utf-8 -*-
"""`seeded` 阶段测试点 ⑦：**多窗口**（同进程多对话窗口，移植自 run_mw.py 的 MW 矩阵核心项）。

窗口级操作一律经 `ChonkClient(window_id=...)` 定向路由；主窗口与对话窗口共享同一进程/同一数据根，
故仍满足「一次启动」。每例开始/结束都清理对话窗口，避免残留互相干扰。
"""

import json
import time

import harness as _h
from chonk_client import ChonkClient

from .framework import case
from .workspace import SCENARIO_MAIN, SCENARIO_PEERS, ensure_scenario


def _wins(env):
    return ((env.req("gui.window.list", {}) or {}).get("windows")) or []


def _wclient(env, wid):
    return ChonkClient(base=env.client.base, window_id=wid, timeout=30)


def _eval(client, expr, default=None):
    try:
        return _h._plain(client.eval(expr))
    except Exception:
        return default


def _eval_str(client, expr):
    v = _eval(client, expr, "")
    return v if isinstance(v, str) else ("" if v is None else str(v))


def _eval_bool(client, expr):
    v = _eval(client, expr, False)
    if isinstance(v, str):
        return v.strip().lower() in ("true", "1")
    return bool(v)


CHAT_INPUT = '[contenteditable][data-drop-target="chat-input"]'


def _chat_text(client):
    return _eval_str(client, "(document.querySelector('.message-list')||"
                             "document.querySelector('.group-board')||document.body).innerText||''")


def _set_chat_input(client, text):
    expr = ("(()=>{const el=document.querySelector(%s);if(!el)return 'no-input';"
            "el.innerHTML='';el.appendChild(document.createTextNode(%s));"
            "el.dispatchEvent(new Event('input',{bubbles:true}));return 'ok'})()"
            % (json.dumps(CHAT_INPUT), json.dumps(text)))
    return _eval(client, expr)


def _click_send(client):
    return _eval(client, "(()=>{const b=[...document.querySelectorAll('.input-actions-right [data-chat-action=\"send\"]')]"
                         ".find(x=>x.getBoundingClientRect().width>0);"
                         "if(!b)return 'no-btn';if(b.disabled)return 'disabled';b.click();return 'ok';})()")


def _wait_win(env, wid, timeout=40):
    c = _wclient(env, wid)
    end = time.time() + timeout
    while time.time() < end:
        try:
            if _eval_bool(c, "!!(document.querySelector('.chat-only-view')"
                             "||document.querySelector('.chat-panel')"
                             "||document.querySelector('.group-board')"
                             "||document.querySelector('.panel-inner'))"):
                return c
        except Exception:
            pass
        time.sleep(0.4)
    raise AssertionError("对话窗口 %s 未就绪（%ss）" % (wid, timeout))


def _open(env, sid, dialog_id=""):
    payload = {"session_id": sid}
    if dialog_id:
        payload["dialog_id"] = dialog_id
    r = env.req("gui.window.open-chat", payload) or {}
    if not r.get("ok") or not r.get("window_id"):
        raise AssertionError("open-chat(%s) 失败：%r" % (sid, r))
    return r["window_id"], _wait_win(env, r["window_id"])


def _close(env, wid):
    try:
        _wclient(env, wid).publish("gui.window.status", {"command": "close"})
    except Exception:
        pass


def _close_all(env):
    for w in _wins(env):
        _close(env, w.get("window_id"))
    end = time.time() + 20
    while time.time() < end and _wins(env):
        time.sleep(0.3)


@case("S-MW-01", "多窗口", "多窗口开关：open-chat ×2 → list 2 → 关一窗不影响另一窗",
      stage="seeded", order=240, fp="24 多窗口模型 MW-T01/MW-T02 · 61 §1 gui.window.*",
      desc="两个会话各开独立对话窗口：window_id 不同、list 2 项、各自 status 有应答；"
           "关闭 w1 收到 gui.window.closed，list 剩 w2 且 w2 仍可应答。")
def s_mw_01_open_close(env):
    _close_all(env)
    s1, s2 = "e2e-mw-a-%s" % env.run_id, "e2e-mw-b-%s" % env.run_id
    for s in (s1, s2):
        env.req("data-session-ensure-session", {"data": {"session_id": s}})
    w1, c1 = _open(env, s1)
    w2, c2 = _open(env, s2)
    env.check("两个 window_id 不同", w1 != w2, (w1, w2))
    lst = env.wait(lambda: _wins(env) if len(_wins(env)) == 2 else None,
                   "gui.window.list == 2", timeout=20)
    env.eq("窗口会话集合", {w.get("session_id") for w in lst}, {s1, s2})
    env.check("w1 status 有应答", "maximized" in (c1.req("gui.window.status", {}) or {}))
    env.check("w2 status 有应答", "maximized" in (c2.req("gui.window.status", {}) or {}))

    env.capture(["gui.window.closed"])
    _close(env, w1)
    ev = env.wait_events("gui.window.closed", lambda p: p.get("window_id") == w1,
                         "gui.window.closed(w1)", timeout=20)
    env.check("关闭事件携带 window_id", (ev or {}).get("window_id") == w1, ev)
    rest = env.wait(lambda: _wins(env) if len(_wins(env)) == 1 else None,
                    "关闭后 list 剩 1", timeout=20)
    env.eq("剩余窗口 = w2", rest[0].get("window_id"), w2)
    env.check("w2 关闭 w1 后仍应答", "maximized" in (c2.req("gui.window.status", {}) or {}))
    _close_all(env)


@case("S-MW-02", "多窗口", "窗口定向控制隔离：w2 最大化不影响主窗",
      stage="seeded", order=250, fp="24 MW-T04 · 61 §1 gui.window.status（按来源窗口）",
      desc="从对话窗口 w2 发 maximize：仅 w2 maximized=true；主窗口仍 false；还原 w2 后主窗不受影响。")
def s_mw_02_directed_isolation(env):
    _close_all(env)
    sid = "e2e-mw-dir-%s" % env.run_id
    env.req("data-session-ensure-session", {"data": {"session_id": sid}})
    wid, wc = _open(env, sid)
    env.check("主窗初始非最大化", env.req("gui.window.status", {}).get("maximized") is False)

    wc.req("gui.window.status", {"command": "maximize"})
    env.wait(lambda: wc.req("gui.window.status", {}).get("maximized") is True,
             "w2 maximized=true", timeout=15)
    env.check("主窗仍非最大化（定向隔离）",
              env.req("gui.window.status", {}).get("maximized") is False)
    wc.req("gui.window.status", {"command": "maximize"})
    env.wait(lambda: wc.req("gui.window.status", {}).get("maximized") is False,
             "w2 已还原", timeout=15)
    _close_all(env)


@case("S-MW-03", "多窗口", "前端本地事件不跨窗：主窗本地事件不入对话窗",
      stage="seeded", order=260, fp="24 MW-T05 · 61 §6.1 前端本地事件",
      desc="主窗与对话窗各注册 `mq.on('session-changed')` 计数 → 主窗 emit 本地事件 → "
           "主窗计数 +1、对话窗计数保持 0；两窗会话归属不变（w2 仍为 s2）。")
def s_mw_03_frontend_isolation(env):
    _close_all(env)
    s1, s2 = "e2e-mw-fe1-%s" % env.run_id, "e2e-mw-fe2-%s" % env.run_id
    for s in (s1, s2):
        env.req("data-session-ensure-session", {"data": {"session_id": s}})
    wid, wc = _open(env, s2)
    spy = ("(()=>{window.__loc=0;"
           "window.mq.on('session-changed',()=>{window.__loc=(window.__loc||0)+1});"
           "return 'ok'})()")
    env.js(spy)
    wc.eval(spy)

    env.emit("session-changed", {"session_id": s1})
    env.wait(lambda: True if int(_h._plain(env.js("window.__loc||0")) or 0) >= 1 else None,
             "主窗收到本地事件", timeout=15)
    time.sleep(0.6)
    env.eq("主窗本地事件计数", int(_h._plain(env.js("window.__loc||0")) or 0), 1)
    env.eq("对话窗未收到主窗本地事件",
           int(_h._plain(wc.eval("window.__loc||0")) or 0), 0)
    row = next((w for w in _wins(env) if w.get("window_id") == wid), {})
    env.eq("对话窗会话归属不变", row.get("session_id"), s2)
    _close_all(env)


@case("S-MW-04", "多窗口", "重复打开同一会话 = 激活已有窗口（不新建）",
      stage="seeded", order=270, fp="24 MW-T07 I-1 ② · 61 §1 gui.window.open-chat",
      desc="对同一 session 连续 open-chat 两次：第二次 activated=true、window_id 相同、list 仍 1 项。")
def s_mw_04_duplicate_activates(env):
    _close_all(env)
    sid = "e2e-mw-dup-%s" % env.run_id
    env.req("data-session-ensure-session", {"data": {"session_id": sid}})
    w1, _c = _open(env, sid)
    r2 = env.req("gui.window.open-chat", {"session_id": sid}) or {}
    env.check("第二次 open-chat 为激活", r2.get("activated") is True, r2)
    env.eq("window_id 不变", r2.get("window_id"), w1)
    env.wait(lambda: len(_wins(env)) == 1, "list 仍 1 项", timeout=15)
    env.note("重复打开语义", r2)
    _close_all(env)


@case("S-MW-05", "多窗口", "新窗口单聊内容：历史哨兵/助手回复上屏（非白窗）",
      stage="seeded", order=280, fp="24 MW · 33 主 chat 窗口 · 61 §1 gui.window.open-chat",
      desc="先跑一轮带哨兵的对话 → open-chat 新建单聊窗口 → 等待 kind 加载完成（无 loading 遮罩）→ "
           "断言对话窗 .message-list 含用户哨兵与 mock 助手回复，且 user/assistant 气泡均存在。")
def s_mw_05_chat_content(env):
    _close_all(env)
    sid = "e2e-mw-chat-%s" % env.run_id
    mark = "E2E-MW-CHAT-%s" % env.run_id
    env.run_turn("请回显这句话：%s" % mark, session_id=sid, timeout=180)
    _wid, wc = _open(env, sid)

    # 1) 加载态必须结束：白窗口/永久 loading 是缺陷，不能只等窗口句柄。
    env.wait(lambda: True if _eval_bool(
        wc, "(()=>{const l=document.querySelector('.chat-only-loading');"
            "return !l && !!document.querySelector('.chat-panel')})()") else None,
        "对话窗加载完成（无 loading 遮罩）", timeout=40)

    def _text():
        return _eval_str(wc, "(document.querySelector('.message-list')||document.body).innerText||''")

    text = env.wait(lambda: _text() if mark in _text() else None,
                    "对话窗消息列表含哨兵", timeout=40)
    env.check("新窗口单聊显示用户哨兵", mark in text, text[:200])
    env.check("新窗口单聊显示助手回复", "mock-reply" in text, text[:200])
    n_user = int(_eval(wc, "document.querySelectorAll('.message-item.user').length", 0) or 0)
    n_asst = int(_eval(wc, "document.querySelectorAll('.message-item.assistant').length", 0) or 0)
    env.check("新窗口单聊 user/assistant 气泡", n_user >= 1 and n_asst >= 1,
              "user=%d assistant=%d" % (n_user, n_asst))

    # 操作后 UI 必须变化：在新窗口发送一条消息 → 消息列表出现该文本 + 助手气泡增加。
    before = _chat_text(wc)
    before_asst = n_asst
    mark2 = "E2E-MW-UI-%s" % env.run_id
    env.eq("新窗口输入框注入", _set_chat_input(wc, mark2), "ok")
    time.sleep(0.2)
    env.eq("新窗口发送按钮可用", _click_send(wc), "ok")
    after = env.wait(lambda: _chat_text(wc) if mark2 in _chat_text(wc) else None,
                     "发送后消息列表出现新文本", timeout=30)
    env.check("发送后 UI 文本变化", after != before, "before=%r after=%r" % (before[-80:], after[-80:]))
    env.wait(lambda: True if int(_eval(wc, "document.querySelectorAll('.message-item.assistant').length", 0) or 0) > before_asst else None,
             "助手气泡增加", timeout=30)
    env.check("发送后助手气泡增加",
              int(_eval(wc, "document.querySelectorAll('.message-item.assistant').length", 0) or 0) > before_asst,
              "before=%d" % before_asst)
    _close_all(env)


@case("S-MW-06", "多窗口", "新窗口多聊内容：展示板参与者/发言上屏（非白窗）",
      stage="seeded", order=290, fp="24 MW · 33 群聊展示板 · 61 §1 gui.window.open-chat(G-105)",
      desc="建 group_chat 会话（2 名参与者）+ 一条带 sender_agent 的发言 → open-chat（带 dialog_id）→ "
           "断言展示板 .gb-msg 含发言内容、.gb-avatar ≥2、发言者名可见。")
def s_mw_06_group_content(env):
    _close_all(env)
    sc = ensure_scenario(env)
    parent = "e2e-mw-gp-%s" % env.run_id
    gid = "e2e-mw-group-%s" % env.run_id
    mark = "E2E-MW-GROUP-%s" % env.run_id

    pres = env.req("data-session-ensure-session", {"data": {"session_id": parent}}) or {}
    dlg = pres.get("dialog_id") or ""
    env.req("data-session-ensure-session", {"data": {
        "session_id": gid, "dialog_id": dlg, "parent_session_id": parent,
        "kind": "group_chat", "lifecycle": "chatting", "agent": SCENARIO_MAIN,
        "scenario_id": sc, "llm": "mock", "purpose": "E2E 多聊窗口",
    }})
    env.req("data-session-group-participants-save", {"data": {
        "session_id": gid,
        "list": [{"agent": a, "role": "r%d" % i}
                 for i, a in enumerate((SCENARIO_MAIN, SCENARIO_PEERS[0]), 1)],
    }})
    env.req("data-session-ensure-turn",
            {"turn_id": "t-" + gid, "session_id": gid, "dialog_id": dlg})
    env.req("data-session-append-message", {"turn_id": "t-" + gid, "dialog_id": dlg, "msg": {
        "role": "assistant", "content": mark + " @%s" % SCENARIO_PEERS[0],
        "session_id": gid, "sender_agent": SCENARIO_MAIN,
        "mentions": [SCENARIO_PEERS[0]],
    }})

    _wid, wc = _open(env, gid, dialog_id=dlg)

    def _board():
        return _eval_str(wc, "(document.querySelector('.group-board')||document.body).innerText||''")

    text = env.wait(lambda: _board() if mark in _board() else None,
                    "群聊展示板含发言内容", timeout=40)
    env.check("新窗口多聊显示发言内容", mark in text, text[:200])
    env.check("新窗口多聊显示发言者",
              (SCENARIO_MAIN in text) or (SCENARIO_MAIN.split("/")[-1] in text), text[:300])
    n_avatars = int(_eval(wc, "document.querySelectorAll('.gb-avatar').length", 0) or 0)
    env.check("新窗口多聊参与者头像 ≥2", n_avatars >= 2, n_avatars)
    env.check("新窗口多聊无加载遮罩",
              not _eval_bool(wc, "!!document.querySelector('.chat-only-loading')"))

    # 操作后 UI 必须变化：点击另一个参与者头像 → 右栏选中项/标题变化。
    before_right = _eval_str(wc, "document.querySelector('.gb-right-name')?.textContent||''")
    clicked = _eval(wc, "(()=>{const a=document.querySelectorAll('.gb-avatar')[1];"
                        "if(!a)return 'no-avatar';a.click();return 'ok'})()")
    if clicked == "ok":
        after_right = env.wait(
            lambda: _eval_str(wc, "document.querySelector('.gb-right-name')?.textContent||''")
            if _eval_str(wc, "document.querySelector('.gb-right-name')?.textContent||''") != before_right else None,
            "点击参与者后右栏变化", timeout=10)
        env.check("点击参与者后 UI 变化", after_right != before_right,
                  "before=%r after=%r" % (before_right, after_right))
    else:
        env.note("参与者点击跳过", clicked)
    _close_all(env)