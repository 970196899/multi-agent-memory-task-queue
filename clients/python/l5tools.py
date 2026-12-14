"""把 L5 记忆库接到任何「函数调用 / 工具调用」模型上：GPT、DeepSeek、通义千问、Kimi、智谱、Ollama 本地模型、Claude API……

只用标准库，拷进项目即可。工具定义和执行都在 L5 服务端（/api/tools.json、/api/tool/<名字>），这里只负责转发，
所以服务端加了工具、改了说明，客户端不用改。

    from l5tools import L5Tools
    mem = L5Tools(url="http://192.168.1.158:9110", token="写入令牌", e5_key="E5 API Key", caller="deepseek-bot")

    # OpenAI 兼容接口（GPT / DeepSeek / Qwen / Kimi / GLM / Ollama ……）
    resp = client.chat.completions.create(model=..., messages=msgs, tools=mem.tools)
    msgs += mem.handle_openai(resp.choices[0].message)      # 执行模型要的工具，返回要追加的 tool 消息

    # Anthropic（Claude API）
    resp = anthropic.messages.create(model=..., messages=msgs, tools=mem.anthropic_tools, system=mem.guide)
    msgs += mem.handle_anthropic(resp)

完整的对话循环见 examples/chat_with_memory.py。
"""

from __future__ import annotations

import json
import os
import urllib.error
import urllib.request

__all__ = ["L5Tools"]


class L5Tools:
    def __init__(self, url: str | None = None, token: str | None = None, e5_key: str | None = None,
                 caller: str | None = None, readonly: bool | None = None, timeout: float = 20):
        self.url = (url or os.getenv("L5_URL") or "http://127.0.0.1:19110").rstrip("/")
        self.token = token if token is not None else os.getenv("L5_TOKEN", "")
        self.e5_key = e5_key if e5_key is not None else os.getenv("L5_E5_KEY", "")
        self.caller = caller or os.getenv("L5_CALLER") or "agent"
        self.readonly = (not self.token) if readonly is None else readonly
        self.timeout = timeout
        self._tools: list[dict] | None = None
        self._guide = ""

    # ---------------- HTTP ----------------

    def _req(self, method: str, path: str, body: dict | None = None) -> dict:
        data = json.dumps(body or {}, ensure_ascii=False).encode() if method == "POST" else None
        req = urllib.request.Request(self.url + path, data=data, method=method)
        req.add_header("Content-Type", "application/json")
        req.add_header("X-L5-Caller", self.caller)
        if self.token:
            req.add_header("X-L5-Token", self.token)
        if self.e5_key:
            req.add_header("X-E5-API-Key", self.e5_key)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as r:
                return json.loads(r.read().decode() or "{}")
        except urllib.error.HTTPError as e:
            msg = e.read().decode(errors="replace")[:300]
            if e.code == 401 and "E5" in msg:
                raise RuntimeError("158 网关拒绝访问：请配置 e5_key（E5 的 API Key）") from None
            raise RuntimeError(f"L5 返回 HTTP {e.code}：{msg}") from None
        except urllib.error.URLError as e:
            raise RuntimeError(f"连不上 L5（{self.url}）：{e.reason}") from None

    def _load(self):
        if self._tools is None:
            r = self._req("GET", "/api/tools.json" + ("?readonly=1" if self.readonly else ""))
            self._tools, self._guide = r.get("tools") or [], r.get("guide") or ""

    # ---------------- 工具定义 ----------------

    @property
    def tools(self) -> list[dict]:
        """OpenAI 函数调用格式（GPT、DeepSeek 等兼容接口直接用）。"""
        self._load()
        return self._tools or []

    @property
    def anthropic_tools(self) -> list[dict]:
        """Anthropic Messages API 格式。"""
        return [{"name": t["function"]["name"], "description": t["function"]["description"],
                 "input_schema": t["function"]["parameters"]} for t in self.tools]

    @property
    def guide(self) -> str:
        """使用说明：放进系统提示词，模型才知道什么时候该查、该写。"""
        self._load()
        return self._guide

    def names(self) -> set[str]:
        return {t["function"]["name"] for t in self.tools}

    # ---------------- 执行 ----------------

    def run(self, name: str, arguments) -> str:
        """执行一个工具，返回给模型看的文字。出错也返回文字（以「出错：」开头），让模型自己看着改。"""
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments or "{}")
            except json.JSONDecodeError as e:
                return f"出错：参数不是合法 JSON（{e}）"
        try:
            r = self._req("POST", f"/api/tool/{name}", arguments or {})
        except RuntimeError as e:
            return f"出错：{e}"
        return ("出错：" if r.get("is_error") else "") + str(r.get("text") or "")

    def handle_openai(self, message) -> list[dict]:
        """OpenAI 兼容接口：传入 assistant 消息（SDK 对象或 dict），执行其中属于 L5 的 tool_calls，返回要追加的 tool 消息。
        别的工具的调用不处理（返回列表里没有它们），由你自己的代码处理。"""
        calls = message.get("tool_calls") if isinstance(message, dict) else getattr(message, "tool_calls", None)
        out, mine = [], self.names()
        for c in calls or []:
            fn = c["function"] if isinstance(c, dict) else c.function
            name = fn["name"] if isinstance(fn, dict) else fn.name
            args = fn["arguments"] if isinstance(fn, dict) else fn.arguments
            cid = c["id"] if isinstance(c, dict) else c.id
            if name in mine:
                out.append({"role": "tool", "tool_call_id": cid, "content": self.run(name, args)})
        return out

    def handle_anthropic(self, response) -> list[dict]:
        """Anthropic Messages API：传入 response，返回 [assistant 消息, user(tool_result) 消息]；没有 L5 的工具调用时返回 []。"""
        blocks = response.content if hasattr(response, "content") else response.get("content", [])
        results, mine = [], self.names()
        for b in blocks:
            typ = b.type if hasattr(b, "type") else b.get("type")
            if typ != "tool_use":
                continue
            name = b.name if hasattr(b, "name") else b["name"]
            if name not in mine:
                continue
            args = b.input if hasattr(b, "input") else b.get("input")
            bid = b.id if hasattr(b, "id") else b["id"]
            text = self.run(name, args)
            results.append({"type": "tool_result", "tool_use_id": bid, "content": text, "is_error": text.startswith("出错：")})
        if not results:
            return []
        content = [b.model_dump() if hasattr(b, "model_dump") else b for b in blocks]
        return [{"role": "assistant", "content": content}, {"role": "user", "content": results}]
