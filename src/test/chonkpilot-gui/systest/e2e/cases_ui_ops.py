# -*- coding: utf-8 -*-
"""`seeded` 阶段测试点 ⑩：**会话导航（原会话抽屉）/ 状态栏 / 长任务状态条目**。

迁移自旧套件（仍保留在 run_all.py）：
* `test_session_drawer.py` → S-SESS-UI-01（工作区树列会话 / 点击开页签 / 活动高亮 / 折叠展开）
* `test_statusbar.py`       → S-STATUS-01（条目化结构 / 语言切换 / DevTools / 记忆总量入口）
                              S-STATUS-02（记忆提取 & 上下文压缩：进行中/失败/完成 + 详情页）
"""

import json
import os
import shutil
import tempfile
import time

from .framework import case


def _js(env, code):
    return env.js(code)


def _mode(env, mode):
    env.js("window.mq.emit('filetree-mode-select', {mode: %s}); 'ok'"
           % json.dumps(mode))
    time.sleep(0.4)


def _left_tabs(env):
    return env.jsj(
        "JSON.stringify([...document.querySelectorAll("
        "'.layout-leaf[data-leaf-id=\"leaf_file\"] > .leaf-main > .leaf-content > .tabbed > .tabbar .tab[data-tab-key]')]"
        ".map(n=>({k:(n.dataset.tabKey||'').split('|')[0],"
        "t:(n.querySelector('.tab-txt')?.textContent||'').trim()||n.title||'',"
        "a:n.classList.contains('active')})))"
    ) or []


def _dialog_of(env, sid):
    for it in ((env.req("data-session-list", {}) or {}).get("list") or []):
        if isinstance(it, dict) and it.get("session_id") == sid and it.get("dialog_id"):
            return it["dialog_id"]
    return ""


def _mk_session(env, sid, title):
    env.req("data-session-ensure-session", {"data": {"session_id": sid}})
    env.req("data-session-title", {"data": {"id": sid, "title": title}})
    return _dialog_of(env, sid)


def _primary_dialog(env):
    r = env.js("(()=>{const b=document.querySelector('.dialog-shell .b-btn--primary');"
               "if(!b)return 'no-btn';b.click();return 'ok';})()")
    env.check("确认对话框", r == "ok", r)
    time.sleep(0.5)


def _toast_texts(env):
    return env.jsj("JSON.stringify([...document.querySelectorAll("
                   "'#b-message-container .b-message-text')].map(e=>e.textContent.trim()))") or []


@case("S-SESS-UI-01", "会话", "会话导航（多 workdir）：工作区树列会话/点击打开页签/活动高亮/折叠展开",
      stage="seeded", order=330, fp="33 工作区树 WorkspaceTree（替代原 SessionsPane 会话抽屉）",
      desc="「工作区」一级段按项目分组列会话（标题）；点会话行 → 树内活动高亮 + 打开工作区页签；"
           "点另一会话 → 活动切换/再开一页；点项目行折叠/展开会话列表。")
def s_sess_ui_01(env):
    s1 = "e2e-sui-a-%s" % env.run_id
    s2 = "e2e-sui-b-%s" % env.run_id
    # 落库确认（ensure/title 为请求-应答；偶发 dialog 自愈重试后仍需可读回）。
    for _ in range(3):
        _mk_session(env, s1, "E2E Drawer One")
        _mk_session(env, s2, "E2E Drawer Two")
        ids = {str(x.get("session_id")) for x in
               ((env.req("data-session-list", {}) or {}).get("list") or [])
               if isinstance(x, dict)}
        if {s1, s2} <= ids:
            break
    env.check("两条会话已落库", {s1, s2} <= ids, sorted(ids)[:6])

    # 多 workdir 后会话挂在「工作区」树（原「会话」一级段已撤）：mode=workspaces。
    _mode(env, "workspaces")
    env.wait(lambda: True if _ws_open(env) else None, "工作区树可见", timeout=20)
    # 树可能在本用例建会话之前就已挂载（ensure-session 不同真实创建面，不广播 session-new）
    # → 显式沿真实消费路径触发一次会话表刷新，消除冷启动竞态（2026-11-22 批跑复现）。
    env.js("window.mq.emit('session-new', {}); 'ok'")
    tabs = _left_tabs(env)
    env.check("左侧导航 = 工作区·项目·会话·记忆·扩展（5 个独立 view）",
              [t.get("k") for t in tabs] == ["workspace", "filetree", "sessions", "memory", "extensions"],
              tabs)

    env.wait(lambda: True if {"E2E Drawer One", "E2E Drawer Two"} <= set(_ws_titles(env))
             else None, "两条会话行就绪", timeout=30)
    env.check("工作区树列出两条会话", {"E2E Drawer One", "E2E Drawer Two"} <= set(_ws_titles(env)),
              _ws_titles(env))

    # 点会话 1 → 树内活动高亮 + 打开工作区页签
    env.check("点击会话 1 行", _ws_click(env, "E2E Drawer One") == "ok")
    env.wait(lambda: True if _ws_active(env) == "E2E Drawer One" else None,
             "会话 1 活动高亮", timeout=15)
    env.eq("活动会话行 = 点击的会话", _ws_active(env), "E2E Drawer One")
    tab = env.wait(lambda: True if "E2E Drawer One" in _ws_tabs(env) else None,
                   "会话 1 工作区页签", timeout=15)
    env.check("打开工作区页签", tab is True, _ws_tabs(env))

    # 点会话 2 → 活动切换（原页签保留，新增一页）
    env.check("点击会话 2 行", _ws_click(env, "E2E Drawer Two") == "ok")
    env.wait(lambda: True if _ws_active(env) == "E2E Drawer Two" else None,
             "会话 2 活动高亮", timeout=15)
    env.eq("活动切换 = 会话 2", _ws_active(env), "E2E Drawer Two")
    env.wait(lambda: True if len(_ws_tabs(env)) >= 2 else None, "两条工作区页签", timeout=15)
    env.check("两会话各开一页签", {"E2E Drawer One", "E2E Drawer Two"} <= set(_ws_tabs(env)),
              _ws_tabs(env))

    # 项目行折叠/展开（v-show → 用可见性判定，不以 DOM 存在为准）
    env.check("点击项目行折叠", _ws_toggle(env) == "ok")
    env.wait(lambda: True if not _ws_titles(env) else None, "折叠后会话行隐藏", timeout=10)
    env.check("折叠后无可见会话行", _ws_titles(env) == [], _ws_titles(env))
    env.check("再次点击项目行展开", _ws_toggle(env) == "ok")
    env.wait(lambda: True if {"E2E Drawer One", "E2E Drawer Two"} <= set(_ws_titles(env))
             else None, "展开后会话行恢复", timeout=10)

    _mode(env, "project")
    errs = [e.get("text") for e in ((env.client.console() or {}).get("entries") or [])
            if e.get("level") == "error"
            and "method not implemented" not in (e.get("text") or "")]
    env.check("会话导航组无前端错误", len(errs) == 0, errs[:3])


def _ctx_items(env):
    return env.jsj("JSON.stringify([...document.querySelectorAll('.ck-ctx-menu .ck-ctx-label')]"
                   ".map(n=>n.textContent.trim()))") or []


def _ctx_click(env, label):
    return env.js("""(()=>{const b=[...document.querySelectorAll('.ck-ctx-menu .ck-ctx-item')]
      .find(n=>((n.querySelector('.ck-ctx-label')||{}).textContent||'').trim()===%s);
      if(!b)return 'no-item';b.dispatchEvent(new MouseEvent('click',{bubbles:true}));return 'ok';})()"""
                   % json.dumps(label))


def _ctx_open(env, sel):
    return env.js("""(()=>{const r=%s;if(!r)return 'no-row';
      r.dispatchEvent(new MouseEvent('contextmenu',{bubbles:true,cancelable:true,
        clientX:420,clientY:320}));return 'ok';})()""" % sel)


@case("S-WS-MENU-01", "工作区", "工作区右键菜单：会话置顶/归档/恢复 + 项目显示归档/置顶",
      stage="seeded", order=331, fp="左侧工作区树 · 右键菜单（2026-11-28）",
      desc="会话右键含 置顶/重命名/在新窗口打开/归档；归档后默认隐藏，项目菜单「显示归档」后灰色置底；"
           "恢复归档回到活动区；项目/会话置顶标记生效。")
def s_ws_menu_01(env):
    sid = "e2e-menu-%s" % env.run_id
    title = "E2E Menu Session"
    # B7：基线必须落在「会话行尚不存在」时（先切到工作区树，再建会话）——
    # 若先 ensure 再建基线，树已渲染该行，`session-new` 刷新不会产生 DOM 变化。
    _mode(env, "workspaces")
    env.wait(lambda: True if _ws_open(env) else None, "工作区树可见", timeout=20)
    env.snap()  # B7：新增会话前基线
    for _ in range(3):
        _mk_session(env, sid, title)
        if sid in {str(x.get("session_id")) for x in
                   ((env.req("data-session-list", {}) or {}).get("list") or []) if isinstance(x, dict)}:
            break
    env.js("window.mq.emit('session-new', {}); 'ok'")
    env.wait(lambda: True if title in _ws_titles(env) else None, "目标会话行就绪", timeout=30)
    env.snap_diff("新增会话后 DOM 变化（工作区树出现新行）")
    row_sel = ("[...document.querySelectorAll('.ws-tree .ws-session')]"
               ".find(x=>((x.querySelector('.ws-label')||{}).textContent||'').trim()===%s)"
               % json.dumps(title))

    # 会话右键：菜单项齐备；置顶 → 行带 pinned。
    env.capture(["data-session-meta-changed", "gui.project.changed"])
    env.snap()  # B7：右键前基线
    env.check("右键会话行", _ctx_open(env, row_sel) == "ok")
    env.snap_diff("打开右键菜单后 DOM 变化（菜单出现）")
    items = _ctx_items(env)
    env.check("会话菜单含 置顶/重命名/在新窗口打开/归档",
              all(x in items for x in ("置顶", "重命名", "在新窗口打开", "归档")), items)
    env.snap()  # B7：置顶前基线
    env.check("点击会话「置顶」", _ctx_click(env, "置顶") == "ok")
    env.wait(lambda: True if env.js("!!document.querySelector('.ws-tree .ws-session.pinned')") is True
             else None, "会话置顶标记", timeout=10)
    env.snap_diff("置顶后 DOM 变化（pinned 标记/排序）")
    env.check("会话行 pinned", env.js("!!document.querySelector('.ws-tree .ws-session.pinned')") is True)
    # 广播证据：菜单 → workspace-action → 数据面写入 → data-session-meta-changed（全局）。
    # env.events 返回 {topic,payload,ts} 信封（不是裸 payload）→ 判据取 payload。
    def _meta_pinned():
        return [e.get("payload") or {} for e in env.events("data-session-meta-changed")
                if (e.get("payload") or {}).get("session_id") == sid
                and (e.get("payload") or {}).get("pinned") is True]

    env.wait(lambda: _meta_pinned() or None, "会话置顶广播", timeout=10)
    env.check("会话置顶产生 meta-changed 广播（pinned=true）", bool(_meta_pinned()),
              (env.events("data-session-meta-changed") or [])[-2:])

    # 归档（空闲会话无需确认）→ 默认隐藏。
    env.check("再次右键会话行", _ctx_open(env, row_sel) == "ok")
    env.snap()  # B7：归档前基线
    env.check("点击会话「归档」", _ctx_click(env, "归档") == "ok")
    env.wait(lambda: True if title not in _ws_titles(env) else None, "归档后默认隐藏", timeout=10)
    env.snap_diff("归档后 DOM 变化（会话行移出活动区）")
    env.check("归档会话默认不显示", title not in _ws_titles(env), _ws_titles(env))

    # 项目右键：显示归档 → 灰色置底可见。
    proj_sel = ("document.querySelector('.ws-tree .ws-project-row')")
    env.check("右键项目行", _ctx_open(env, proj_sel) == "ok")
    pitems = _ctx_items(env)
    env.check("项目菜单含 置顶/重命名/在资源管理器/ PowerShell / CMD /复制路径/显示归档/清理归档/删除",
              all(any(lbl in x for x in pitems) for lbl in
                  ("置顶", "重命名", "在资源管理器", "PowerShell", "CMD", "复制路径", "显示归档", "清理归档", "删除")),
              pitems)
    env.check("点击项目「显示归档」", _ctx_click(env, "显示归档") == "ok")
    env.wait(lambda: True if env.js("!!document.querySelector('.ws-tree .ws-session.archived')") is True
             else None, "归档行显示", timeout=15)
    env.check("归档行灰色置底（archived class）",
              env.js("!!document.querySelector('.ws-tree .ws-session.archived')") is True)

    # 恢复归档 → 回到活动区（不再 archived）。
    env.check("右键归档行", _ctx_open(env, row_sel) == "ok")
    env.check("点击会话「恢复归档」", _ctx_click(env, "恢复归档") == "ok")
    env.wait(lambda: True if env.js("!!document.querySelector('.ws-tree .ws-session.archived')") is False
             else None, "恢复归档", timeout=10)
    env.check("恢复后不再 archived",
              env.js("!!document.querySelector('.ws-tree .ws-session.archived')") is False)

    # 项目置顶标记（菜单项变成取消置顶）。
    env.check("右键项目行（置顶）", _ctx_open(env, proj_sel) == "ok")
    env.check("点击项目「置顶」", _ctx_click(env, "置顶") == "ok")
    env.wait(lambda: True if env.js("!!document.querySelector('.ws-tree .ws-project-row .ws-pin')") is True
             else None, "项目置顶标记", timeout=10)
    env.check("项目行 pinned", env.js("!!document.querySelector('.ws-tree .ws-project-row .ws-pin')") is True)
    def _proj_pinned():
        return [e.get("payload") or {} for e in env.events("gui.project.changed")
                if any((x or {}).get("pinned") is True
                       for x in ((e.get("payload") or {}).get("projects") or []))]

    env.wait(lambda: _proj_pinned() or None, "项目置顶广播", timeout=10)
    env.check("项目置顶产生 project.changed 广播", bool(_proj_pinned()),
              (env.events("gui.project.changed") or [])[-2:])
    env.check("右键项目行（取消置顶）", _ctx_open(env, proj_sel) == "ok")
    env.check("点击项目「取消置顶」", _ctx_click(env, "取消置顶") == "ok")
    env.wait(lambda: True if env.js("!!document.querySelector('.ws-tree .ws-project-row .ws-pin')") is False
             else None, "取消置顶", timeout=10)

    # 能力验证：模拟 LLM/插件（服务端发布）直接发 `workspace-action`（与菜单同一主题）→
    # 后端执行 + 广播 → 本窗口行状态随 data-session-meta-changed 收敛。
    row_pin = ("(()=>{const r=[...document.querySelectorAll('.ws-tree .ws-session')]"
               ".find(x=>((x.querySelector('.ws-label')||{}).textContent||'').trim()===%s);"
               "return !!(r&&r.classList.contains('pinned'));})()" % json.dumps(title))
    env.check("工具动作前会话仍置顶", env.js(row_pin) is True)
    raw = env.publish("workspace-action", {
        "kind": "session", "session_id": sid, "work_dir": env.workspace, "pinned": False})
    env.check("workspace-action 受理", (raw or {}).get("ok") is True
              and (((raw or {}).get("result") or {}).get("ok") is True), raw)
    env.wait(lambda: True if env.js(row_pin) is False else None,
             "工具触发的取消置顶经广播生效", timeout=10)
    env.check("工具动作与菜单同主题（广播收敛）", env.js(row_pin) is False)

    _mode(env, "project")


@case("S-WS-DRAG-01", "工作区", "项目拖拽排序：同分区内拖拽 → gui.project.update{order} 持久化",
      stage="seeded", order=332, fp="左侧工作区树 · 项目拖拽排序（2026-11-28）",
      desc="临时添加项目 B（gui.project.add）→ 两个项目行；合成 HTML5 拖拽把首行拖到次行 → "
           "GUI 发送 order 全量数组 → gui.project.list 顺序变为 B 在前。")
def s_ws_drag_01(env):
    bdir = tempfile.mkdtemp(prefix="e2e-ws-drag-")
    try:
        env.req("gui.project.add", {"work_dir": bdir})
        _mode(env, "workspaces")
        env.wait(lambda: True if _ws_open(env) else None, "工作区树可见", timeout=20)
        env.wait(lambda: True if int(env.js(
            "document.querySelectorAll('.ws-tree .ws-project-row').length") or 0) >= 2 else None,
            "两个项目行", timeout=20)
        before = env.jsj("JSON.stringify([...document.querySelectorAll('.ws-tree .ws-project-row')]"
                         ".map(n=>n.getAttribute('title')))") or []
        env.check("初始项目行 ≥2", len(before) >= 2, before)

        res = env.js("""(()=>{const rows=[...document.querySelectorAll('.ws-tree .ws-project-row')];
          if(rows.length<2)return 'no-rows';
          const a=rows[0], b=rows[1], dt=new DataTransfer();
          a.dispatchEvent(new DragEvent('dragstart',{bubbles:true,cancelable:true,dataTransfer:dt}));
          b.dispatchEvent(new DragEvent('dragover',{bubbles:true,cancelable:true,dataTransfer:dt}));
          b.dispatchEvent(new DragEvent('drop',{bubbles:true,cancelable:true,dataTransfer:dt}));
          a.dispatchEvent(new DragEvent('dragend',{bubbles:true,cancelable:true,dataTransfer:dt}));
          return 'ok';})()""")
        env.check("合成拖拽事件", res == "ok", res)

        want = os.path.normcase(os.path.normpath(bdir))

        def ordered():
            ps = (env.req("gui.project.list", {}) or {}).get("projects") or []
            wds = [os.path.normcase(os.path.normpath(p.get("work_dir") or "")) for p in ps]
            return wds if len(wds) >= 2 and wds[0] == want else None

        env.wait(ordered, "项目顺序持久化（B 在前）", timeout=15)
        wds = ordered()
        env.check("拖拽后 gui.project.list 顺序 = B 在前", bool(wds), wds)
        env.check("原首项目已移到第二位", len(wds) >= 2 and wds[1] != want, wds[:3])
    finally:
        try:
            env.req("gui.project.remove", {"work_dir": bdir})
        except Exception:
            pass
        shutil.rmtree(bdir, ignore_errors=True)
        _mode(env, "project")


def _ws_open(env):
    """工作区树面板是否可见（切到 workspaces 模式后首帧/异步切换的等待判据）。"""
    return bool(env.js("(()=>{const n=document.querySelector('.ws-tree');"
                       "return !!(n&&n.getBoundingClientRect().width>0);})()"))


def _ws_titles(env):
    """工作区树中**可见**的会话行标题（v-show 折叠时 width=0）。"""
    return env.jsj("""JSON.stringify([...document.querySelectorAll('.ws-tree .ws-session')]
      .filter(n=>n.getBoundingClientRect().width>0)
      .map(n=>((n.querySelector('.ws-label')||{}).textContent||'').trim()))""") or []


def _ws_active(env):
    r = env.jsj("""JSON.stringify((()=>{const n=[...document.querySelectorAll('.ws-tree .ws-session.active')]
      .find(x=>x.getBoundingClientRect().width>0);
      return n?((n.querySelector('.ws-label')||{}).textContent||'').trim():''})())""") or ""
    return str(r)


def _ws_tabs(env):
    # v10（2026-11-30）：右侧聊天取消页签栏 → 以「已挂载的聊天实例」为用户可见的页签等价物
    # （最多 3 个 LRU，data-session-title = 会话标题）。
    return env.jsj("JSON.stringify([...document.querySelectorAll('.ws-pane[data-session-title]')]"
                   ".map(n=>(n.getAttribute('data-session-title')||'').trim()))") or []


def _ws_click(env, title):
    return env.js("""(()=>{const rows=[...document.querySelectorAll('.ws-tree .ws-session')];
      const r=rows.find(x=>((x.querySelector('.ws-label')||{}).textContent||'').trim()===%s);
      if(!r)return 'no-row';r.dispatchEvent(new MouseEvent('click',{bubbles:true}));return 'ok';})()"""
                   % json.dumps(title))


def _ws_toggle(env):
    return env.js("""(()=>{const r=document.querySelector('.ws-tree .ws-project-row');
      if(!r)return 'no-row';r.dispatchEvent(new MouseEvent('click',{bubbles:true}));return 'ok';})()""")


def _task_state(env, kind):
    return env.jsj("JSON.stringify((()=>{const e=document.querySelector("
                   "'.statusbar .sb-task[data-task=\"%s\"]');if(!e)return null;"
                   "return {text:((e.querySelector('.sb-task-state')||{}).textContent||'').trim(),"
                   "cls:e.className||''}})())" % kind)


def _detail_text(env, kind):
    return str(env.js("(()=>{const e=document.querySelector("
                      "'.task-detail[data-detail=\"%s\"]');"
                      "return e?(e.textContent||'').replace(/\\s+/g,' ').trim():''})()"
                      % kind) or "")


def _active_tab(env):
    return str(env.js("document.querySelector('.code-view .tb-tab.active .tb-name')"
                      "?.textContent?.trim() || ''") or "")


def _notice(env, payload):
    env.js("window.mq.emitRemote({type:'tool-notify', payload: JSON.stringify(%s)}); 'ok'"
           % json.dumps(payload))


@case("S-STATUS-01", "状态栏", "状态栏条目化结构 / 语言切换 / DevTools / 记忆总量入口",
      stage="seeded", order=340, fp="33 状态栏（test_statusbar SB1–SB5）",
      desc="状态栏存在且无配置菜单、两枚长任务条目；语言切换 2 按钮且点击 active 移动；"
           "DevTools 条目 + `gui.devtools.open` 可用；启用记忆后显示数字总量，点击弹分类列表 → "
           "选中开内容编辑框（取消）。")
def s_status_01_structure(env):
    env.wait(lambda: True if env.js("!!document.querySelector('.statusbar')") is True else None,
             "状态栏存在", timeout=20)
    env.check("状态栏存在", env.js("!!document.querySelector('.statusbar')") is True)
    menu = int(env.js("document.querySelectorAll('.statusbar .sb-menu').length") or 0)
    tasks = int(env.js("document.querySelectorAll('.statusbar .sb-task[data-task]').length") or 0)
    env.check("无配置菜单 + 两条长任务条目", menu == 0 and tasks == 2,
              "menu=%d tasks=%d" % (menu, tasks))

    # 语言切换（记录初始 active，切走再切回，保证后续用例语言不变）
    btns = int(env.js("document.querySelectorAll('.lang-switcher .lang-btn').length") or 0)
    first = str(env.js("document.querySelector('.lang-switcher .lang-btn.active')"
                       "?.textContent?.trim() || ''") or "")
    env.check("语言切换 2 按钮 + 初始 active", btns == 2 and bool(first),
              "n=%d active=%r" % (btns, first))
    env.js("(()=>{const bs=[...document.querySelectorAll('.lang-switcher .lang-btn')];"
           "const b=bs.find(x=>!x.classList.contains('active'));if(b)b.click();return 'ok'})()")
    time.sleep(0.7)
    second = str(env.js("document.querySelector('.lang-switcher .lang-btn.active')"
                        "?.textContent?.trim() || ''") or "")
    env.check("点击后 active 移动", bool(second) and second != first,
              "before=%r after=%r" % (first, second))
    env.js("(()=>{const bs=[...document.querySelectorAll('.lang-switcher .lang-btn')];"
           "const b=bs.find(x=>x.textContent.trim()===%s);if(b)b.click();return 'ok'})()"
           % json.dumps(first))
    env.wait(lambda: True if str(env.js(
        "document.querySelector('.lang-switcher .lang-btn.active')"
        "?.textContent?.trim() || ''")) == first else None,
        "语言切回初始", timeout=15)

    # DevTools
    dbg = int(env.js("(()=>[...document.querySelectorAll('.statusbar [title]')]"
                     ".filter(e=>(e.getAttribute('title')||'').includes('DevTools')).length)()") or 0)
    dev_ok = True
    try:
        env.req("gui.devtools.open", {})
    except Exception:
        dev_ok = False  # 无返回的本地事件：正常不抛；抛错 = 通道不可用
    env.check("DevTools 条目 + 打开通道可用", dbg >= 1 and dev_ok, "dbg=%d" % dbg)

    # 记忆总量入口（启用 → 数字 → 分类列表 → 编辑框 → 取消 → 还原）
    cat = "e2e_sb_%s" % env.run_id
    try:
        env.req("data-memory-save", {"data": {"category": cat, "content": "SB-MEM"}})
        env.req("data-prj-config-save", {"data": {"key": "memory.enabled", "value": "true"}})
        mem = env.wait(lambda: str(env.js(
            "document.querySelector('.statusbar .sb-mem-value')?.textContent?.trim() || ''") or "")
            if str(env.js("document.querySelector('.statusbar .sb-mem-value')"
                          "?.textContent?.trim() || ''") or "").isdigit() else None,
            "记忆总量显示数字", timeout=20)
        env.check("记忆总量为数字", str(mem).isdigit(), mem)
        env.js("document.querySelector('.statusbar .sb-mem')?.click(); 'ok'")
        items = env.wait(lambda: int(env.js(
            "document.querySelectorAll('.mem-cat-list .mem-cat-item').length") or 0)
            if int(env.js("document.querySelectorAll('.mem-cat-list .mem-cat-item').length")
                   or 0) >= 1 else None, "记忆分类列表 ≥1", timeout=20)
        env.check("记忆分类列表可见", int(items) >= 1, items)
        env.js("document.querySelector('.mem-cat-list .mem-cat-item')?.click(); 'ok'")
        env.wait(lambda: True if env.js(
            "!!document.querySelector('.dialog-shell .text-edit-dialog-body textarea')")
            is True else None, "记忆内容编辑框出现", timeout=15)
        env.check("选中分类打开内容编辑框", env.js(
            "!!document.querySelector('.dialog-shell .text-edit-dialog-body textarea')") is True)
        env.js("(()=>{const d=document.querySelector('.dialog-shell');if(!d)return 'no-dialog';"
               "const b=[...d.querySelectorAll('button')].find(x=>/取消|cancel/i.test(x.textContent));"
               "if(b)b.click();return 'ok'})()")
        env.wait(lambda: True if env.js("!document.querySelector('.text-edit-dialog-body')")
                 is True else None, "编辑框关闭", timeout=15)
    finally:
        try:
            env.req("data-prj-config-save", {"data": {"key": "memory.enabled", "value": "false"}})
            env.req("data-memory-delete", {"data": {"category": cat}})
        except Exception:
            pass
        # 启用记忆期间可能触发真实提取；关闭后等状态条目回落「未启用」再交给 S-STATUS-02，
        # 否则存量的 memory-start/done 会与本用例合成的 notice 交错（2026-11-22 批跑复现）。
        try:
            env.wait(lambda: True if "未启用" in (
                (_task_state(env, "memory") or {}).get("text") or "") else None,
                "记忆条目回落未启用（存量提取收口）", timeout=20)
        except Exception:
            pass
        time.sleep(0.4)

    errs = [e.get("text") for e in ((env.client.console() or {}).get("entries") or [])
            if e.get("level") == "error"]
    env.check("状态栏结构组无前端错误", len(errs) == 0, errs[:3])


@case("S-STATUS-02", "状态栏", "长任务状态条目：记忆提取/上下文压缩的进行中、失败、完成与详情页",
      stage="seeded", order=350, fp="33 状态栏长任务条目（test_statusbar SB7/SB8）",
      desc="tool-notify(memory-start) → 条目「记忆沉淀中」+ is-progress，点击开详情页；"
           "plugin-failure → 「失败」+ is-error 且 done 不覆盖错误；compress-start/done → "
           "「压缩中」详情页 → 「压缩完成」。")
def s_status_02_tasks(env):
    env.wait(lambda: True if "未启用" in ((_task_state(env, "memory") or {}).get("text") or "")
             and "空闲" in ((_task_state(env, "compress") or {}).get("text") or "") else None,
             "长任务条目基线（未启用/空闲）", timeout=20)
    mem0 = _task_state(env, "memory") or {}
    cmp0 = _task_state(env, "compress") or {}
    env.check("基线：记忆未启用 / 压缩空闲",
              "未启用" in (mem0.get("text") or "") and "空闲" in (cmp0.get("text") or ""),
              (mem0, cmp0))

    _notice(env, {"notice": "memory-start", "plugin": "memory", "session_id": "e2e-stb",
                  "turn_id": "t-e2e-stb-1", "message": "正在沉淀记忆…",
                  "message_id": "e2e-stb-mem-start"})
    mem1 = env.wait(lambda: _task_state(env, "memory")
                    if "记忆沉淀中" in ((_task_state(env, "memory") or {}).get("text") or "")
                    else None, "记忆提取进行中", timeout=15)
    env.check("记忆进行中文案 + 进行中色",
              "is-progress" in (mem1.get("cls") or ""), mem1)

    env.js("document.querySelector('.statusbar .sb-task[data-task=\"memory\"]')?.click(); 'ok'")
    env.eq("记忆详情页标题", _active_tab(env), "记忆提取详情")
    mtxt = env.wait(lambda: _detail_text(env, "memory")
                    if "记忆沉淀中" in _detail_text(env, "memory")
                    and "最近一次任务" in _detail_text(env, "memory") else None,
                    "记忆详情文本", timeout=15)
    env.check("记忆详情含状态 + 最近一次任务 + 去设置",
              "去设置" in mtxt and bool(env.js(
                  "!!document.querySelector('.task-detail[data-detail=\"memory\"] "
                  "[data-action=\"go-settings\"]')")))

    # 失败优先：worker 失败后仍会补发 done。批跑中若本机真实记忆 worker 的 notice 交错，
    # 状态会被合法地推回 running/done（新任务）——按「失败 → done 紧邻」重发，最多 3 次；
    # message_id 每次都不同（前端按 message_id 幂等去重，复用会被忽略）。
    mem3 = {}
    for tries in range(1, 4):
        _notice(env, {"notice": "plugin-failure", "plugin": "memory", "kind": "save",
                      "reason": "stb-boom", "message": "记忆沉淀失败：stb-boom",
                      "message_id": "e2e-stb-mem-fail-%d" % tries})
        mem2 = env.wait(lambda: _task_state(env, "memory")
                        if "失败" in ((_task_state(env, "memory") or {}).get("text") or "")
                        else None, "记忆失败态", timeout=15)
        if tries == 1:
            env.check("记忆失败态 + 错误色", "is-error" in (mem2.get("cls") or ""), mem2)
            env.check("记忆详情含失败原因", "stb-boom" in _detail_text(env, "memory"))
        _notice(env, {"notice": "memory-done", "plugin": "memory", "session_id": "e2e-stb",
                      "turn_id": "t-e2e-stb-1", "message": "记忆沉淀完成",
                      "message_id": "e2e-stb-mem-done-%d" % tries})
        time.sleep(0.6)
        mem3 = _task_state(env, "memory") or {}
        if "失败" in (mem3.get("text") or ""):
            break
        env.note("失败→done 被真实 notice 交错，重试 #%d：%r" % (tries, mem3))
    env.check("失败优先于 done（错误态不被完成覆盖）", "失败" in (mem3.get("text") or ""),
              {"tries": tries, "state": mem3})

    _notice(env, {"notice": "compress-start", "plugin": "compress", "session_id": "e2e-stb",
                  "turn_id": "t-e2e-stb-2", "message": "正在压缩上下文…",
                  "message_id": "e2e-stb-cmp-start"})
    cmp1 = env.wait(lambda: _task_state(env, "compress")
                    if "压缩中" in ((_task_state(env, "compress") or {}).get("text") or "")
                    else None, "压缩进行中", timeout=15)
    env.check("压缩进行中文案 + 进行中色",
              "is-progress" in (cmp1.get("cls") or ""), cmp1)
    env.js("document.querySelector('.statusbar .sb-task[data-task=\"compress\"]')?.click(); 'ok'")
    env.eq("压缩详情页标题", _active_tab(env), "上下文压缩详情")
    ctxt = env.wait(lambda: _detail_text(env, "compress")
                    if "压缩中" in _detail_text(env, "compress")
                    and "最近一次任务" in _detail_text(env, "compress") else None,
                    "压缩详情文本", timeout=15)
    env.check("压缩详情含状态 + 最近一次任务 + 去设置",
              "去设置" in ctxt and bool(env.js(
                  "!!document.querySelector('.task-detail[data-detail=\"compress\"] "
                  "[data-action=\"go-settings\"]')")))

    _notice(env, {"notice": "compress-done", "plugin": "compress", "session_id": "e2e-stb",
                  "turn_id": "t-e2e-stb-2", "message": "上下文压缩完成",
                  "message_id": "e2e-stb-cmp-done"})
    cmp2 = env.wait(lambda: _task_state(env, "compress")
                    if "压缩完成" in ((_task_state(env, "compress") or {}).get("text") or "")
                    else None, "压缩完成态", timeout=5)
    env.check("压缩完成文案", "压缩完成" in (cmp2.get("text") or ""), cmp2)

    errs = [e.get("text") for e in ((env.client.console() or {}).get("entries") or [])
            if e.get("level") == "error"]
    env.check("长任务条目组无前端错误", len(errs) == 0, errs[:3])