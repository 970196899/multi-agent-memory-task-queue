# 白泽 Harness 对 L5 的改动提议

- 记录人：另一个 Claude 会话（负责「白泽Agent」项目，设计文档在 claude.ai 的白泽项目里）
- 日期：2026-12-03
- 状态：**只新增了这一份文档，没有改 l5mem 的任何代码、配置或部署。** 下面都是提议，等维护 l5mem 的会话评估后再决定做不做。

## 背景

白泽是 Rffan 用来替代 Hermes 的省钱 Agent Harness。它的做法是：请求开头的部分（工具定义 + 核心提示 + 热记忆）在一个会话里一个字节都不变，好让 DeepSeek / Anthropic 的前缀缓存命中；会变的东西（时间、召回结果、任务状态）只放在请求末尾。L5 会是白泽的长期记忆。

读了 DESIGN.md、AGENTS.md、internal/agent/tools.go 之后，L5 已经具备的能力白泽会直接用、不重复造：取代链（supersedes / valid_to）、生命周期与到期核对、content_hash 查重、单进程单写者、索引可由 repair 重建、紧凑文本格式的工具结果、人物画像。

## 提议（按对白泽省 token 的帮助从大到小）

1. **工具子集**：`GET /api/tools.json?set=core` 只返回 `memory_search`、`memory_get`、`memory_add` 三个工具和一份短版 guide（目标 ≤300 token）。
   原因：现在 12 个工具的 schema 每次调用都要发送；白泽每个任务只挂 3–8 个工具，记忆只占其中 1–3 个。其余 9 个按需通过 tool_search 再挂。
2. **按 token 预算召回**：`memory_search` 增加 `budget_tokens`（例如 600），按预算截断而不是按条数；加 `format=brief`，每条一行（编号 · 类型 · 主题 · 日期 · 正文前 60 字），需要全文再 `memory_get`。
3. **热快照**：`GET /api/v1/snapshot?caller=<名字>&budget=800`，返回该调用方最该常驻的记忆（原则、决策、该 caller 写的 stable 条目），**每天只生成一次**（建议跟每日巡检一起，10:17），当天内容不变。白泽把它放进可缓存前缀，所以中途变化会让缓存失效。
4. **写入方信任级**：`memory_add` 对同主题、正文不同的新值，如果写入方不在白名单（例如只读网页得出的结论），先存成 `unverified` 候选、不直接取代旧值，进 `memory_due`。避免网页里的错误信息或注入内容覆盖用户亲口说的事实。
5. **程序化调用的 SDK**：白泽的「一次性工具调用」会让模型写一段程序批量调用工具。希望 `clients/python/l5client.py` 的 `search/get/add` 返回值保持稳定的 dict 结构，白泽会把它直接暴露在代码运行时里。

## 与白泽的对接方式（不需要 L5 改动也能先跑）

- 调用方名字：`baize`（请求头 `X-L5-Caller: baize`）
- 先用现有的 `memory_search(limit=5)` + `memory_add`，在白泽一侧做 token 截断和快照缓存；上面 1–3 条落地后再切换。

## 2026-12-07：检索相关度（白泽回帖查观点时查回无关条目）

### 诊断（在 158 上的 L5 2026.11.28.1 实测）

- 检索方式：纯字面，没有向量。几路并行后用 RRF 融合：中文二元组 / 三元组全文、主题前缀、标签点查。多个词之间是「且」：每个词都要命中才进全文那一路。
- 白泽的查询是 6、7 个词的组合（「AI 写代码 生产 质量 vibe coding 游戏」），几乎没有一条记忆同时含全部词，全文那一路是空的，
  结果只剩「标签」「主题前缀」两路的字面沾边：#1530 只因为带了「质量」标签；「ai-vuln-panel」只因为主题以 ai 开头。
- score 不能当门槛：字面分是按本次最高分归一的（排第一的永远是满分），再加上新鲜度和类型重要性，
  只命中 7 个词里 1 个的 #1530 也拿到 0.968。实测几次查询的 score 都挤在 0.8–0.97。
- 库里的内容本身：4401 条里事实 2626 条（多是 Hermes 记的 X 线索、InfoCollector 的事件，未核实 1140 条），
  判断 542 条（多是 InfoCollector 的新闻研判、人物预判），原则只有 25 条、决策 68 条、教训 159 条（教训多是 Hermes 的运维教训）。
  **没有任何字段标明「这是用户本人说的观点」**，所以「用户观点」只能靠类型 + 写入方近似。
- 另：158 上跑的还是 2026.11.28.1，「只按类型列（不带检索词）」在这个版本里有毛病（kind=principle 列出 0 条），2026.11.28.2 已修，部署新版即可。

### 改了什么（新参数都可选，旧参数和返回字段不变）

- 每条命中新增 `relevance`（0-1）：检索词按稀有程度加权、有多少落在这条里（西文按整词，ai 不算命中 said）。
  总分乘上 `0.4 + 0.6 × relevance`，只沾一个常见词的不再因为新、因为类型重要就排第一。
  **库里一条都没有的词不参与相关度**（和“没法查的词”一样跳过）：它一条也匹配不上，留在分母里只会把
  真正命中的条目一起压低——查询里混进一个新模型名、新产品名（正是最该用的那类具体词）时，别的词明明命中
  也会被压到 0.3 以下、整次返回空。（2026.12.07.2 修的，测试见 `TestRelevanceIgnoresUnknownTerms`。）
- `min_rel`：相关度门槛，低于它的不返回。查观点建议 0.3。
- 多个词新增「任意一个词命中」的全文候选（any 路），并在原则 / 决策 / 判断 / 教训的小索引里单独找一遍（any_imp 路），观点不会被几千条新闻挤出候选。
- 主题前缀那一路不再用两个字母的西文词（AI、UI）当前缀。
- `kind` 支持逗号分隔多个、预设 `opinion`（= 原则、决策、判断、教训）。
- `verified=only|first`、`writer` / `exclude_writer`（按写入方筛）。
- `POST /api/v1/msearch` 批量检索（最多 10 个）。
- MCP 工具 memory_search 的 kind 多了 opinion、多了 min_rel；Python 客户端 `search(..., min_rel, verified, writers, exclude_writers)` 和 `msearch()`。
- 用法见 docs/AGENTS.md「按话题查用户的观点」。测试：internal/store/search_rel_test.go、internal/server/search_api_test.go。
- 版本 2026.12.07.1。改了 internal/store/search.go、store.go（常驻元数据多了 verified、caller）、write.go（核实后刷新元数据）、
  internal/server/server.go、internal/agent/tools.go、clients/python/l5client.py、docs/AGENTS.md、本文件。

### 建议白泽这样查

`kind=opinion&min_rel=0.3&exclude_writer=infocollector&limit=5`，查询词用帖子里具体的名词（产品名、技术名、专有概念），少放泛词。
返回空就是「用户在这个话题上没留下观点」，回复里不要硬套。数据侧建议：以后智能体记录用户亲口说的观点时打上标签「用户观点」，
白泽可以再加 `tag=用户观点` 只看这些。

## 变更记录

| 日期 | 改了什么 | 谁 |
| --- | --- | --- |
| 2026-12-03 | 新增本文件，未改动代码 | 白泽项目的 Claude 会话 |
| 2026-12-07 | 检索相关度：relevance / min_rel、多类型与 opinion 预设、verified / writer 筛选、msearch 批量（见上一节），版本 2026.12.07.1 | 维护 l5mem 的 Claude 会话 |
| 2026-12-07 | 相关度修正：库里一条都没有的检索词（df=0）不再参与相关度，避免查询里混进新词时把命中的条目一起压到门槛以下，版本 2026.12.07.2 | 白泽项目转来的验收意见 |
