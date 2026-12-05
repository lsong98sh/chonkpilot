# -*- coding: utf-8 -*-
"""`seeded` 阶段测试点 ㉛：**资源面板四段 + 扩展页五子 tab + 知识树 + 原语面板**
（迁移自 run_explore_kb C1–C4）。

* 左侧 = 5 个独立 view 的固定页签（工作区/项目/会话/记忆/扩展，顺序固定；无旧「知识库/工具」）；
* 5 个 pane、`v-show` 恰一个可见；扩展页 5 子 tab + 级别选择器 + 唯一知识树；
* 扩展页单类型树：根行 = 类型目录，展开后仅该类型分类目录可见；
* 工具子 tab → server → `*.tool.md`，点击打开 PrimitivePanel（预览/基本信息/摘要/参数/正文 +
  底部保存/恢复）。
"""

import json

from .framework import case

# 2026-11-28：左侧 = layout fixed-tabs 叶子（leaf_file）里的 5 个独立 view 页签。
LEFT_LEAF = '.layout-leaf[data-leaf-id="leaf_file"]'
# v10/v11：扩展区 5 个独立 view 由子布局 extension-layout 承载（左侧竖排、仅图标）
EXT_LEAF = '.layout-leaf[data-leaf-id="extension_root"]'
TAB_SEL = LEFT_LEAF + ' > .leaf-main > .leaf-content > .tabbed > .tabbar .tab[data-tab-key]'
MODE_VIEW = {
    "workspaces": "workspace",
    "project": "filetree",
    "sessions": "sessions",
    "memory": "memory",
    "extensions": "extensions",
}
TAB_LABELS = {
    "workspace": ("工作区", "Workspaces"),
    "filetree": ("项目", "Project"),
    "sessions": ("会话", "Sessions"),
    "memory": ("记忆", "Memory"),
    "extensions": ("扩展", "Extensions"),
}


def _tabs(env):
    return env.jsj(
        "JSON.stringify([...document.querySelectorAll(%s)].map(n=>({"
        "k:n.dataset.tabKey||'',"
        "t:(n.querySelector('.tab-txt')?.textContent||'').trim()||n.title||'',"
        "a:n.classList.contains('active')})))" % json.dumps(TAB_SEL)
    ) or []


def _active_view(env):
    for t in _tabs(env):
        if t.get("a"):
            return str(t.get("k") or "").split("|")[0]
    return ""


def _switch(env, mode, ext=None):
    payload = {"mode": mode}
    if ext:
        payload["ext"] = ext
    view = MODE_VIEW.get(mode, mode)
    env.js("window.mq.emit('filetree-mode-select', %s); 'ok'" % json.dumps(payload))
    return env.wait(lambda: True if _active_view(env) == view else None,
                    "切换到 %s" % mode, timeout=15)


def _ext_tabs(env):
    """扩展区 5 个固定页签（数据身份 = data-view-key ext-*）"""
    return env.jsj(
        "JSON.stringify([...document.querySelectorAll(%s)].map(n=>({"
        "k:n.dataset.viewKey||'',"
        "t:(n.querySelector('.tab-txt')?.textContent||'').trim()||n.title||'',"
        "a:n.classList.contains('active')})))" % json.dumps(EXT_LEAF + ' > .leaf-main > .leaf-content > .tabbed > .tabbar .tab[data-view-key^="ext-"]')
    ) or []


def _ext_active(env):
    for t in _ext_tabs(env):
        if t.get("a"):
            return str(t.get("k") or "")
    return ""


def _kb_rows(env):
    return env.jsj("""JSON.stringify([...document.querySelectorAll(
      '.knowledge-tree .tree-row')].filter(n=>n.offsetParent!==null)
      .map(n=>({t:n.textContent.trim(),d:n.classList.contains('is-dir')})))""") or []


def _label(r):
    return str(r.get("t") or "").split("\u22ef")[0].strip()


def _ensure_root(env):
    """展开可见树根：已展开则不动（避免反手折叠），未展开才点击。"""
    return env.js("""(()=>{const els=[...document.querySelectorAll(
      '.knowledge-tree .tree-row.is-dir')].filter(n=>n.offsetParent!==null);
      if(!els.length)return 'no-root';const r=els[0];
      if(r.getAttribute('data-expanded')==='true')return 'ok';
      const a=r.querySelector('.arrow');
      (a||r).dispatchEvent(new MouseEvent('click',{bubbles:true}));return 'ok';})()""")


def _click_dir(env, name):
    return env.js("""(()=>{const els=[...document.querySelectorAll(
      '.knowledge-tree .tree-row.is-dir')].filter(n=>n.offsetParent!==null);
      const el=els.find(n=>n.textContent.trim().split(/[\\s\u22ef]+/)[0]===%s);
      if(!el)return 'no-dir';el.dispatchEvent(new MouseEvent('click',{bubbles:true}));
      return 'ok';})()""" % json.dumps(name))


def _click_file(env, name):
    return env.js("""(()=>{const els=[...document.querySelectorAll(
      '.knowledge-tree .tree-row:not(.is-dir)')].filter(n=>n.offsetParent!==null);
      const el=els.find(n=>n.textContent.trim().split(/[\\s\u22ef]+/)[0]===%s);
      if(!el)return 'no-file';el.dispatchEvent(new MouseEvent('click',{bubbles:true}));
      return 'ok';})()""" % json.dumps(name))


@case("S-EXPLORE-01", "知识库", "左侧五页签/扩展五子 tab/单类型知识树/原语面板五页签",
      stage="seeded", order=334, fp="左侧资源面板 · run_explore_kb C1–C4",
      desc="左侧 = 5 个独立 view 的固定页签（工作区/项目/会话/记忆/扩展，顺序固定，无旧知识库/工具）；"
           "5 个 pane 且仅 1 个可见；扩展页 5 子 tab + 级别按钮 + 唯一知识树；知识/技能单类型树根与分类目录；"
           "工具树根存在（app 级工具面为 0，D-71）；点开原语 → 预览/基本信息/摘要/参数/正文 + 保存/恢复。")
def s_explore_01(env):
    tabs = env.wait(lambda: _tabs(env) if len(_tabs(env)) >= 5 else None,
                    "左侧固定页签", timeout=20)
    keys = [str(t.get("k") or "").split("|")[0] for t in tabs]
    env.eq("左侧 5 个独立 view 页签（顺序固定）", keys,
           ["workspace", "filetree", "sessions", "memory", "extensions"])
    texts = [t.get("t") for t in tabs]
    env.check("页签含 工作区/项目/会话/记忆/扩展",
              all(any(lbl in (tt or "") for tt in texts) for lbl in ("工作区", "项目", "会话", "记忆", "扩展")),
              texts)
    env.check("无旧「知识库/工具」一级页签",
              not any((tt or "").strip() in ("知识库", "工具", "Knowledge", "Tools") for tt in texts), texts)

    env.check("切到扩展页", _switch(env, "extensions") is True)
    env.check("5 个 pane 且仅 1 个可见",
              int(env.js("document.querySelectorAll('.layout-leaf[data-leaf-id=\"leaf_file\"] > .leaf-main > .leaf-content > .tabbed > .tab-body > .pane[data-tab-key]').length") or 0) == 5
              and int(env.js("""[...document.querySelectorAll('.layout-leaf[data-leaf-id="leaf_file"] > .leaf-main > .leaf-content > .tabbed > .tab-body > .pane[data-tab-key]')]
                .filter(n=>getComputedStyle(n).display!=='none').length""") or 0) == 1)
    subs = [t.get("t") for t in _ext_tabs(env)]
    env.eq("扩展页 5 子 tab", subs, ["知识", "技能", "工具", "命令", "智能体"])
    env.check("扩展页作用域选择器存在", env.js("!!document.querySelector('.ext-scope')") is True)
    env.check("仅 1 棵知识树（lazyTabs = 首次激活才挂载）", int(env.js(
        "document.querySelectorAll('.knowledge-tree').length") or 0) == 1)

    # 页签点击 + toggle（工作区 ↔ 扩展）
    env.js("""(()=>{const el=document.querySelector('.layout-leaf[data-leaf-id="leaf_file"]'
      + ' .tab[data-tab-key^="filetree|"]');
      if(el)el.dispatchEvent(new MouseEvent('click',{bubbles:true}));return 'ok';})()""")
    env.wait(lambda: True if _active_view(env) == "filetree" else None,
             "点击页签切项目", timeout=10)
    env.check("页签点击切项目", _active_view(env) == "filetree")
    env.check("项目树可见", env.js("""(()=>{const p=document.querySelector(
      '.layout-leaf[data-leaf-id="leaf_file"] > .leaf-main > .leaf-content > .tabbed > .tab-body > .pane[data-tab-key^="filetree|"]');
      return !!p && getComputedStyle(p).display!=='none';})()""") is True)
    env.js("window.mq.emit('filetree-mode-toggle'); 'ok'")
    env.wait(lambda: True if _active_view(env) == "workspace" else None, "toggle 切工作区", timeout=10)
    env.check("filetree-mode-toggle 切工作区", _active_view(env) == "workspace")
    env.js("window.mq.emit('filetree-mode-toggle'); 'ok'")
    env.wait(lambda: True if _active_view(env) == "extensions" else None, "再次 toggle 切扩展", timeout=10)
    env.check("再次 filetree-mode-toggle 切扩展", _active_view(env) == "extensions")

    # 单类型树：知识 / 技能
    for ext, lab, root_prefix in (("resource", "知识", ("知识", "Resources")),
                                  ("skill", "技能", ("技能", "Skill"))):
        env.js("window.mq.emit('filetree-mode-select', %s); 'ok'"
               % json.dumps({"mode": "extensions", "ext": ext}))
        env.wait(lambda: True if _ext_active(env) == "ext-" + ext else None,
                 "扩展子 tab %s 激活" % lab, timeout=10)
        rows = env.wait(lambda: _kb_rows(env) if _kb_rows(env) else None,
                        "%s 树行" % lab, timeout=20)
        env.check("%s 根行存在" % lab,
                  bool(_label(rows[0])) and any(p in _label(rows[0]) for p in root_prefix),
                  _label(rows[0]))
        env.check("点击 %s 树根" % lab, _ensure_root(env) == "ok")
        dirs = env.wait(lambda: (lambda rr: rr if len(rr) >= 2 and any(
            r.get("d") and _label(r) != _label(rr[0]) for r in rr) else None)(_kb_rows(env)),
            "%s 分类目录" % lab, timeout=20)
        labels = {_label(r) for r in dirs if r.get("d")}
        env.check("%s 不含其它类型目录" % lab,
                  not (labels & {"tools", "prompts", "resources", "skills", "agents"}), sorted(labels)[:8])
        env.check("%s 根下有分类目录" % lab,
                  bool(labels & {"core", "go", "ui", "ux", "browser", "desktop"}), sorted(labels)[:8])

    # 工具树：类型根存在即可 —— **app 级工具面为 0**（D-71/2026-11-04：工具契约由插件仓
    # `<plugin>/src/tools/<cat>/` 自持，`src/initdata/capability/tools` 不存在、发行目录不聚合），
    # 故 app 级工具树**按设计为空**（不再依赖旧构建残留的分类目录）。
    env.js("window.mq.emit('filetree-mode-select', %s); 'ok'"
           % json.dumps({"mode": "extensions", "ext": "tool"}))
    env.wait(lambda: True if _ext_active(env) == "ext-tool" else None, "工具子 tab 激活", timeout=10)
    rows = env.wait(lambda: _kb_rows(env) if _kb_rows(env) else None, "工具树行", timeout=20)
    env.check("工具树根行存在", bool(rows) and "工具" in _label(rows[0]), _label(rows[0]))
    _ensure_root(env)
    tool_cats = [r for r in _kb_rows(env)[1:] if r.get("d")]
    env.check("app 级无工具分类目录（core 工具面=0，契约插件自持）",
              tool_cats == [], [_label(r) for r in tool_cats][:8])
    env.note("工具原语文件", "app 级 capability/tools 按设计为空（工具经插件/网关提供）")

    # 原语面板：从「技能」树打开一个 .skill.md（app 级资源仍有文件）
    env.js("window.mq.emit('filetree-mode-select', %s); 'ok'"
           % json.dumps({"mode": "extensions", "ext": "skill"}))
    env.wait(lambda: True if _ext_active(env) == "ext-skill" else None, "技能子 tab 激活", timeout=10)
    _ensure_root(env)
    env.wait(lambda: True if len(_kb_rows(env)) >= 2 else None, "技能树分类", timeout=20)
    cat = next((_label(r) for r in _kb_rows(env)[1:] if r.get("d")), "")
    if cat:
        env.js("""(()=>{const els=[...document.querySelectorAll(
          '.knowledge-tree .tree-row.is-dir')].filter(n=>n.offsetParent!==null);
          const el=els.find(n=>n.textContent.trim().split(/[\s⋯]+/)[0]===%s);
          if(el)(el.querySelector('.arrow')||el).dispatchEvent(new MouseEvent('click',{bubbles:true}));
          return 'ok';})()""" % json.dumps(cat))
    files = env.wait(lambda: (lambda rr: rr if any(
        str(_label(r)).endswith(".md") for r in rr) else None)(_kb_rows(env)),
        "技能目录下 *.md", timeout=25)
    env.check("技能分类下有原语文件", bool(files), [_label(r) for r in files][:6])
    target = next((_label(r) for r in files if str(_label(r)).endswith(".md")), None)
    if target:
        env.check("点击技能原语文件", _click_file(env, target) == "ok", target)
        panel = env.wait(lambda: True if env.js(
            "(()=>{const ps=[...document.querySelectorAll('.prim-panel')];"
            "return ps.some(p=>p.getBoundingClientRect().width>0)})()") is True else None,
            "原语面板打开", timeout=20)
        env.check("PrimitivePanel 打开", panel is True)
        info = env.jsj("""JSON.stringify((()=>{const P=[...document.querySelectorAll('.prim-panel')]
          .find(n=>n.getBoundingClientRect().width>0);if(!P)return null;
          const TP=P.closest('.tab-panel');const H=TP?TP.querySelector('.code-header'):null;
          return {tabs:[...P.querySelectorAll('.b-tabs-header .b-tabs-item')]
                    .map(n=>n.textContent.trim()),
                  headerName:(H&&H.querySelector('.file-name')||{}).textContent||'',
                  typeTag:(H&&H.querySelector('.file-type-tag')||{}).textContent||'',
                  panelTypeTag:!!P.querySelector('.prim-type-tag,.prim-head'),
                  hasPath:!!P.querySelector('.prim-path'),
                  dataPath:String(P.dataset.path||''),
                  hasTitleInput:!!P.querySelector('.prim-title'),
                  hasAiFooter:!!P.querySelector('.pf-footer-ai'),
                  footer:(P.querySelector('.prim-footer')||{}).textContent||''};})())""") or {}
        tabs = info.get("tabs") or []
        env.check("原语五页签（预览/基本信息/摘要/参数或参考/正文）",
                  len(tabs) == 5 and tabs[0] == "预览" and tabs[1] == "基本信息"
                  and tabs[2] == "摘要" and tabs[3] in ("参数", "参考") and tabs[4] == "正文",
                  tabs)
        # 2026-11-30 用户口径：类型标签**只放预览区第一行**（.code-header），内容区不再画第二行；
        # 顶部文件名/路径/三入口移除；AI 操作（正文/摘要）移到底部左侧。
        env.check("类型标签只在预览第一行（面板内无第二行）",
                  bool(str(info.get("typeTag") or "").strip())
                  and info.get("panelTypeTag") is False, info)
        env.check("预览第一行有文件名",
                  bool(str(info.get("headerName") or "").strip()), info.get("headerName"))
        env.check("顶部文件名 / 路径 / 三入口已移除",
                  info.get("hasPath") is False and info.get("hasTitleInput") is False, info)
        env.check("面板身份 = 打开的原语文件（data-path）",
                  str(info.get("dataPath") or "").endswith(str(target or "")), info.get("dataPath"))
        env.check("AI 操作在底部左侧（页签内不再有操作条）",
                  info.get("hasAiFooter") is True, info)
        env.check("底部有保存/恢复",
                  ("保存" in str(info.get("footer") or "") or "Save" in str(info.get("footer") or ""))
                  and ("恢复" in str(info.get("footer") or "")
                       or "Restore" in str(info.get("footer") or "")), info.get("footer"))
    else:
        env.check("找到技能原语文件", False, [_label(r) for r in files][:5])

    env.js("window.mq.emit('preview-tab-close-all'); 'ok'")
    env.js("window.mq.emit('filetree-mode-select', {mode:'project'}); 'ok'")

    errs = [e.get("text") for e in ((env.client.console() or {}).get("entries") or [])
            if e.get("level") == "error"
            and "method not implemented" not in (e.get("text") or "")]
    env.check("资源面板组无前端错误", len(errs) == 0, errs[:3])