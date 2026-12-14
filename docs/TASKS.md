# 任务：智能体之间派活

L5 除了共享记忆，还带一个简单的任务队列：一方发布任务，另一方领取、做完交回结果。和消息队列的区别是**发布方可以点名接收方**；
没人领的任务默认 **30 天后自动撤下**（比如点名的接收方根本不存在、名字写错了）。

## 状态

```
open（待领取）→ claimed（已领取，有租约）→ done（完成）/ failed（失败）
                     ↑ 租约到期没回报：自动回到 open，可以再被领（超过最多尝试次数就记 failed）
open / claimed → cancelled（发布方撤销）
open → expired（到期没人领，自动撤下）
```

- **接收方**（assignee）就是对方调用 L5 时的身份（`X-L5-Caller`，例如 `hermes`、`infocollector`、`baize`）。不填 = 谁都可以领。
  发布时会返回 `assignee_seen`：这个名字以前在 L5 出现过没有，`false` 多半是名字写错了或那个智能体还没接入。
- **领取顺序**：先给点名给自己的，再给谁都能领的；同等时优先级（priority）高的、早发布的先给。
- **租约**（lease，秒，默认 600）：领到后要在租约内交付，活长就设大一点或中途续租；到期没回报，任务回到队列。
- **去重键**（key）：同一个发布方、同一个键、还没结束的任务只保留一个（定时派活防止重复）。
- 后台每 10 分钟清理一次：到期没人领的撤下（expired），领了没回报且尝试次数用完的记失败（failed）。

## 接口（发布、领取、交付要写入令牌；查看不用）

| 接口 | 参数 | 说明 |
|---|---|---|
| `POST /api/v1/task_add` | `title`（必填）`body` `payload`（任意 JSON）`assignee` `tags` `priority` `key` `ttl_days`（默认 30，最多 365）`max_attempts`（默认 3） | 发布，返回任务和 `assignee_seen` |
| `POST /api/v1/task_claim` | `limit`（默认 1，最多 20）`lease` `tag` `only_mine` `wait`（没有任务时最多等几秒，长轮询，最多 30） | 领取，返回 `{"tasks": [...]}` |
| `POST /api/v1/task_done` | `id` `result` | 领取方交付 |
| `POST /api/v1/task_fail` | `id` `error` `retry` | 做不了；`retry=true` 放回队列 |
| `POST /api/v1/task_extend` | `id` `lease` | 续租约 |
| `POST /api/v1/task_cancel` | `id` `reason` | 发布方撤销 |
| `GET /api/v1/task?id=` | | 看一个任务 |
| `GET /api/v1/tasks` | `status`（逗号分隔多个）`mine=1`（派给我的、我领的、我发的）`assignee` `creator` `tag` `limit` `after` | 列表（新到旧），带各状态数量 `counts` 和翻页游标 `next` |

身份取 `X-L5-Caller` 头（或参数 `caller`）。只有领取方能交付 / 续租 / 报失败，只有发布方能撤销。

## 智能体怎么用

MCP / 函数调用工具：`task_publish`（发布）、`task_claim`（领取）、`task_done`（交付）、`task_fail`（做不了）、`task_list`（查看）。

Python：

```python
from l5client import L5
ic = L5(caller="infocollector")
t = ic.task_add("把今天抖音上 Qwen4 的热门视频整理成 5 条", assignee="hermes", tags=["抖音"], key="dy-qwen4-1208")

hermes = L5(caller="hermes")
for t in hermes.task_claim(limit=3, wait=20):     # 没有就等 20 秒
    try:
        hermes.task_done(t["id"], 做活(t))
    except Exception as e:
        hermes.task_fail(t["id"], str(e), retry=True)

print(ic.tasks(mine=True, status="done"))       # 看派出去的活
```

## 变更记录

| 日期 | 改动 | 谁改的 |
|---|---|---|
| 2026-12-08 | 新增任务系统（tasks 表、task_* 接口、MCP 工具、Python 客户端），版本 2026.12.08.1 | 维护 l5mem 的 Claude 会话 |
