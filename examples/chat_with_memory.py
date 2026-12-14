"""带 L5 长期记忆的对话机器人：任何 OpenAI 兼容接口的模型都能用（GPT、DeepSeek、通义、Kimi、智谱、Ollama……）。

    pip install openai
    export L5_URL=http://192.168.1.158:9110 L5_TOKEN=写入令牌 L5_E5_KEY=E5的APIKey L5_CALLER=deepseek-bot
    # DeepSeek
    export OPENAI_BASE_URL=https://api.deepseek.com OPENAI_API_KEY=sk-... MODEL=deepseek-chat
    # GPT
    export OPENAI_API_KEY=sk-... MODEL=gpt-4.1
    python examples/chat_with_memory.py
"""

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "clients", "python"))

from openai import OpenAI  # noqa: E402

from l5tools import L5Tools  # noqa: E402

client = OpenAI()  # 读 OPENAI_API_KEY / OPENAI_BASE_URL
model = os.getenv("MODEL", "deepseek-chat")
mem = L5Tools()
msgs = [{"role": "system", "content": "你是一个有长期记忆的助手。\n\n" + mem.guide}]

while True:
    try:
        q = input("\n你：").strip()
    except EOFError:
        break
    if not q:
        continue
    msgs.append({"role": "user", "content": q})
    for _ in range(6):  # 一轮里最多连着调几次工具
        m = client.chat.completions.create(model=model, messages=msgs, tools=mem.tools).choices[0].message
        msgs.append(m.model_dump(exclude_none=True))
        if not m.tool_calls:
            print("\n助手：" + (m.content or ""))
            break
        for c in m.tool_calls:
            print(f"  [调用 {c.function.name} {c.function.arguments}]")
        msgs += mem.handle_openai(m)
