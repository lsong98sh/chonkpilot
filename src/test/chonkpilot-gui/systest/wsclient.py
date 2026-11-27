# -*- coding: utf-8 -*-
"""最小 WebSocket 客户端（仅测试用；RFC 6455 子集）。

只覆盖插件桥/前端通道所需：文本消息、close、ping/pong、分片累积。
不引入第三方依赖（e2e 环境无 websockets 包）。
"""

import base64
import hashlib
import os
import socket
import struct


class WSConn:
    def __init__(self, url, timeout=10):
        # url 形如 ws://127.0.0.1:1234/ws?token=xxx
        rest = url[len("ws://"):] if url.startswith("ws://") else url
        hostport, _, path = rest.partition("/")
        path = "/" + path
        host, _, port = hostport.partition(":")
        self.sock = socket.create_connection((host, int(port or 80)), timeout=timeout)
        self.sock.settimeout(timeout)
        self._buf = b""
        key = base64.b64encode(os.urandom(16)).decode().strip()
        req = (
            "GET %s HTTP/1.1\r\n"
            "Host: %s\r\n"
            "Upgrade: websocket\r\n"
            "Connection: Upgrade\r\n"
            "Sec-WebSocket-Key: %s\r\n"
            "Sec-WebSocket-Version: 13\r\n"
            "\r\n" % (path, hostport, key)
        )
        self.sock.sendall(req.encode())
        head = b""
        while b"\r\n\r\n" not in head:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise OSError("websocket handshake closed")
            head += chunk
        head, _, rest = head.partition(b"\r\n\r\n")
        self._buf = rest
        lines = head.decode("latin1").split("\r\n")
        if not lines or "101" not in lines[0]:
            raise OSError("websocket handshake failed: %s" % lines[0] if lines else "")
        accept = ""
        for line in lines[1:]:
            k, _, v = line.partition(":")
            if k.strip().lower() == "sec-websocket-accept":
                accept = v.strip()
        want = base64.b64encode(hashlib.sha1((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest()).decode()
        if accept and accept != want:
            raise OSError("websocket accept mismatch")

    # ── 发送 ────────────────────────────────────────────────
    def send_text(self, text):
        self._send_frame(0x1, text.encode("utf-8"))

    def _send_frame(self, opcode, payload):
        mask = os.urandom(4)
        n = len(payload)
        header = bytearray([0x80 | opcode])
        if n < 126:
            header.append(0x80 | n)
        elif n < (1 << 16):
            header.append(0x80 | 126)
            header += struct.pack("!H", n)
        else:
            header.append(0x80 | 127)
            header += struct.pack("!Q", n)
        header += mask
        masked = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
        self.sock.sendall(bytes(header) + masked)

    # ── 接收 ────────────────────────────────────────────────
    def recv_text(self):
        """阻塞读一条完整文本消息；对端关闭 → OSError。"""
        buf = bytearray()
        while True:
            fin, opcode, payload = self._recv_frame()
            if opcode == 0x8:  # close
                raise OSError("websocket closed by peer")
            if opcode == 0x9:  # ping → pong
                self._send_frame(0xA, payload)
                continue
            if opcode == 0xA:  # pong
                continue
            if opcode in (0x1, 0x2, 0x0):
                buf += payload
                if fin:
                    return buf.decode("utf-8", errors="replace")

    def _recv_exact(self, n):
        while len(self._buf) < n:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise OSError("websocket closed")
            self._buf += chunk
        out, self._buf = self._buf[:n], self._buf[n:]
        return out

    def _recv_frame(self):
        b1, b2 = self._recv_exact(2)
        fin = bool(b1 & 0x80)
        opcode = b1 & 0x0F
        masked = bool(b2 & 0x80)
        n = b2 & 0x7F
        if n == 126:
            n = struct.unpack("!H", self._recv_exact(2))[0]
        elif n == 127:
            n = struct.unpack("!Q", self._recv_exact(8))[0]
        mask = self._recv_exact(4) if masked else b""
        payload = self._recv_exact(n) if n else b""
        if masked:
            payload = bytes(c ^ mask[i % 4] for i, c in enumerate(payload))
        return fin, opcode, payload

    def close(self):
        try:
            self._send_frame(0x8, b"")
        except Exception:
            pass
        try:
            self.sock.close()
        except Exception:
            pass