# -*- coding: utf-8 -*-
"""插件桥最小客户端（L4 验收用）：行分隔 JSON 帧（req/res/evt/ctl）。

仅实现测试所需：hello / 能力方法调用 / 工具主题绑定 / 接收下行帧。
权威协议：`chonkpilot-plugin-framework/plugin/src/protocol`（帧）+ 本文 transport 说明。

传输（2026-11-27，S4）：**只有 `ws://host:port/ws?token=…`**（UDS/TCP 已删除）。
"""

import json
import os
import queue
import threading
import time

from wsclient import WSConn


class PluginClient:
    def __init__(self, addr, timeout=10):
        self.addr = addr
        self.timeout = timeout
        self._next = 0
        self._mu = threading.Lock()
        self._pending = {}
        self._events = queue.Queue()
        self._closed = False
        if not addr.startswith("ws://"):
            raise ValueError("插件桥地址必须是 ws://host:port/ws?token=…（S4 起唯一传输）: %r" % (addr,))
        self.ws = WSConn(addr, timeout=timeout)
        self._reader = threading.Thread(target=self._read_loop, daemon=True)
        self._reader.start()

    # ── 公共 API ────────────────────────────────────────────
    def hello(self, plugin_id):
        return self.call("plugin.hello", {"id": plugin_id})

    def bind(self, subject):
        return self.call("plugin.tool.bind", {"subject": subject})

    def call(self, name, payload=None, timeout=None):
        """发 req → 等同 id 的 res；返回 res 帧（dict）。"""
        with self._mu:
            self._next += 1
            fid = self._next
            self._pending[fid] = queue.Queue(maxsize=1)
        self._send({"k": "req", "id": fid, "name": name, "payload": payload})
        try:
            return self._pending[fid].get(timeout=timeout or self.timeout)
        finally:
            with self._mu:
                self._pending.pop(fid, None)

    def recv_event(self, timeout=5):
        """取一条非 res 帧（evt/ctl/req）；超时返回 None。"""
        try:
            return self._events.get(timeout=timeout)
        except queue.Empty:
            return None

    def close(self):
        self._closed = True
        try:
            self.ws.close()
        except Exception:
            pass

    # ── 内部 ────────────────────────────────────────────────
    def _send(self, frame):
        data = json.dumps(frame, ensure_ascii=False)
        if self.ws is not None:
            self.ws.send_text(data)
            return
        self.sock.sendall((data + "\n").encode("utf-8"))

    def _read_loop(self):
        try:
            while not self._closed:
                if self.ws is not None:
                    msg = self.ws.recv_text()
                    self._dispatch(msg)
                    continue
                chunk = self.sock.recv(65536)
                if not chunk:
                    break
                self._buf += chunk
                while b"\n" in self._buf:
                    line, self._buf = self._buf.split(b"\n", 1)
                    if not line.strip():
                        continue
                    self._dispatch(line)
        except Exception:
            pass
        finally:
            with self._mu:
                pending = list(self._pending.items())
            for _, q in pending:
                try:
                    q.put({"k": "res", "ok": False, "errors": ["connection closed"]})
                except Exception:
                    pass

    def _dispatch(self, raw):
        try:
            f = json.loads(raw)
        except Exception:
            return
        if f.get("k") == "res":
            with self._mu:
                q = self._pending.get(f.get("id"))
            if q is not None:
                q.put(f)
        else:
            self._events.put(f)


def default_plugin_addr():
    """插件桥默认地址（WS 统一后）：**必须**由宿主/harness 注入实际地址。

    `CHONK_PLUGIN_LISTEN` 只给监听地址；令牌来自 `CHONKPILOT_PLUGIN_WS_TOKEN`，
    这里拼成测试客户端可直接 dial 的 URL。
    """
    addr = os.environ.get("CHONK_PLUGIN_LISTEN", "").strip()
    if not addr:
        raise RuntimeError("未注入 CHONK_PLUGIN_LISTEN（ws://host:port/ws）—— 插件桥无默认地址")
    token = os.environ.get("CHONKPILOT_PLUGIN_WS_TOKEN", "").strip()
    if token and "token=" not in addr:
        addr += ("&" if "?" in addr else "?") + "token=" + token
    return addr


def wait_socket(addr, timeout=30):
    """等插件桥 socket 可连接（GUI 就绪后桥仍可能有短暂窗口）。"""
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            c = PluginClient(addr, timeout=2)
            c.close()
            return True
        except Exception as e:  # noqa: BLE001
            last = e
            time.sleep(0.3)
    raise RuntimeError("插件桥 %s 在 %ss 内不可连接: %s" % (addr, timeout, last))
