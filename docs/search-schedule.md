# 智能搜索与定时任务

两项能力都按需启用。应用继续使用现有的 `Agent.Run`、`Stream` 和业务工具。初始化时选择模型、工具、搜索服务和存储。任务创建工具接受名称、单次执行指令、可选的时间规则和结束条件。

## 最小接入

下面的函数可放进已有应用。传入支持工具调用的模型和 Tavily API Key。启动后保持 Agent 存活，应用退出时调用 `agent.Close(ctx)`。

```go
package assistant

import (
    "fmt"
    "time"

    zhizhi "github.com/cocoyes/zhizhi-agent-runtime"
    "github.com/cocoyes/zhizhi-agent-runtime/adapter/search/tavily"
    "github.com/cocoyes/zhizhi-agent-runtime/model"
    "github.com/cocoyes/zhizhi-agent-runtime/schedule"
    "github.com/cocoyes/zhizhi-agent-runtime/search"
    "github.com/cocoyes/zhizhi-agent-runtime/tool"
)

func NewAssistant(m model.Model, key string, store schedule.Store) (zhizhi.Agent, error) {
    return zhizhi.New(
        zhizhi.WithModel(m),
        zhizhi.WithSearch(search.Config{
            Provider: tavily.New(tavily.Config{APIKey: key}),
            Mode: search.Auto,
        }),
        zhizhi.WithSchedule(schedule.Config{
            Store: store, // nil uses process memory
            Timezone: "Asia/Shanghai",
            DefaultInterval: 24 * time.Hour,
            OnEvent: func(e schedule.Event) { fmt.Println(e.RunID, e.Sequence, e.Type) },
            OnResult: func(r schedule.Run) { fmt.Println(r.TaskID, r.Status) },
            OnError: func(err error) { fmt.Println(err) },
        }),
        zhizhi.WithScheduledToolFilter(func(s tool.Spec) bool {
            switch s.ID {
            case "smart_search", "task_memory_get", "task_memory_set":
                return true
            }
            return false
        }),
    )
}
```

```go
resp, err := agent.Run(ctx, zhizhi.Request{
    UserID: "tenant-a/user-42",
    SessionID: "chat-7",
    Input: "每天早上九点整理过去 24 小时的 AI 新闻，中文回答，附来源，不要重复。",
    Metadata: map[string]any{
        "timezone": "Asia/Shanghai", "city": "Shanghai",
        "country": "CN", "language": "zh-CN",
    },
})
```

宿主从认证信息中提供全局唯一的 UserID。访问任务按用户隔离，SessionID 仅标识来源会话。任务工具缺少用户身份时拒绝操作。回调中的 `r.Snapshot.SessionID` 和 `r.Snapshot.UserID` 可用于投递。框架不写入应用的聊天记录。

## 当前时间

启用搜索或任务工具时，框架会在每次运行时给系统提示追加当前日期和时间，格式为 `YYYY-MM-DD HH:MM:SS`。同一次运行中的多轮搜索共享这个时间，后台任务每次触发时重新取值。无需手动拼接时间。已有的时区配置用于计算当地时间，系统提示中不显示星期或时区。没有配置时使用 UTC。

## 搜索

`smart_search` 返回查询、去重后的证据和警告，外层模型组织答案。位置提示仅从 `country`、`region`、`city`、`language` 提取。Auto 和 Deep 的英文规划提示词优先使用请求明确指定的地点，新闻查询通过搜索词表达地区。Tavily 适配器仅在通用搜索中传入国家参数。Fast 直接提交查询和语言提示，适用于已改写的搜索词。

| 模式 | 默认轮数 | 默认请求上限 | 策略 |
| --- | ---: | ---: | --- |
| Auto | 2 | 6 | 独立查询并发，下一轮用已有证据补缺 |
| Fast | 1 | 1 | 无规划模型调用 |
| Deep | 4 | 12 | 多轮补查，Tavily 使用 advanced |

默认每轮至多 4 个请求，并发上限 3，每次最多 5 条结果，总超时 30 秒。`search.Config` 可调整这些限制和 `Prompt`。默认规划使用本次运行的模型、调用预算和中间件。显式传入 `search.Config.Model` 时由业务方管理独立模型的费用和限额。自定义 `search.Provider` 需要响应 context 取消并支持并发。独立调用可使用 `search.New(cfg)` 和 `engine.Search(ctx, request, metadata, observer)`。搜索请求会发往提供商，避免将敏感数据写入问题。

## 工具与调度

前台自动注册 `task_create`、`task_list`、`task_get`、`task_update`、`task_pause`、`task_resume`、`task_cancel`、`task_run`、`task_history`。后台隐藏这些管理工具，提供 `task_memory_get` 和 `task_memory_set`。框架维护上次执行时间、成功时间和计数，业务记忆先暂存，成功后提交。后台复用初始化注册的工具、MCP、Skill、审批与复杂规划。请求级工具和临时权限不会持久化。建议通过 `WithScheduledToolFilter` 配置后台白名单，在 Guard 中使用 `zhizhi.TaskFromContext(ctx)` 核验执行身份。

时间规则支持 `interval`、`daily`、`weekly`、`once`、`cron`。每周的 0 表示星期日。Cron 使用五段表达式。一次性任务支持 RFC3339、本地时间、today/tomorrow 配合 HH:MM 或相对秒数。时区依次取规则、Metadata、调度器配置、UTC。容器需要具备 IANA 时区数据。省略规则使用默认间隔，首次触发在一个间隔后。固定间隔按经过的秒数计算，每天和每周按当地日历计算。

### 限制次数和截止时间

例如用户要求“每隔 10 分钟搜索一次 Go 发布动态，共 5 次”，模型可以向 `task_create` 传入以下参数。

```json
{
  "name": "Go 发布动态",
  "instruction": "搜索最新的 Go 发布公告，列出新增内容和官方链接。",
  "schedule": {"type": "interval", "interval_seconds": 600},
  "max_runs": 5
}
```

- `max_runs` 是任务自创建起允许的自动执行总次数。省略或创建时传 0 表示不限。每次成功领取自动执行时计一次，失败或中断也计入。手动运行、审批恢复不消耗额外次数，停机期间合并补跑只计一次。
- `expires_at` 是可选的 RFC3339 截止时间，例如 `2030-06-01T18:00:00+08:00`。到达该时刻后不会启动新的执行。已开始的执行可以完成，包括等待审批的执行。暂停期间也会到期。
- 任一条件达到后，调度器将没有在途执行的任务标记为 `completed`，清空下次执行时间，保留记忆和历史。用 `task_get` 或 `task_list` 查看 `scheduled_run_count`。若已经执行 2 次，想再执行 3 次，应设置 `max_runs: 5`。
- `task_update` 省略的限制保持不变。传 `max_runs: 0` 取消次数限制，传 `clear_expires_at: true` 取消截止时间。Go 侧使用 `schedule.Definition.MaxRuns` 和 `ExpiresAt` 设置限制，更新时用 `ClearMaxRuns` 和 `ClearExpiresAt` 显式清除。

### 调度器生命周期

`WithSchedule` 自动启动并随 Agent 关闭。需要自行管理生命周期时，改用以下方式，按示例逆序释放。一个 Scheduler 绑定一个执行器。独立使用 `schedule.New` 时可直接配置 `Executor`。

```go
s, err := schedule.New(schedule.Config{Store: store})
if err != nil { return err }
agent, err := zhizhi.New(zhizhi.WithModel(m), zhizhi.WithScheduler(s))
if err != nil { return err }
defer agent.Close(context.Background())
if err := s.Start(serviceCtx); err != nil { return err }
defer s.Close(context.Background())
```

自动模式通过 `s, ok := zhizhi.SchedulerOf(agent)` 获取调度器。`s.Get(ctx, userID, taskID)` 验证所有权。`s.Store()` 和 `s.EventStore()` 是宿主用的底层接口，直接查询 History、Run 或 Events 之前须核对所属任务和用户。

## 由应用选择存储

框架内置 `schedule.NewMemoryStore()`，不连接数据库，也不创建表。应用可以将已有数据库、键值存储或内部服务封装为 [schedule.Store](../schedule/store.go)。应用自行管理数据模型、连接、迁移、加密和清理。任务与执行记录需要一起提交，过程事件可以独立保存。

```go
func TaskOptions(tasks schedule.Store, events schedule.EventStore) zhizhi.Option {
    return zhizhi.WithSchedule(schedule.Config{
        Store: tasks,
        EventStore: events,
    })
}
```

| 注入方式 | 任务与执行历史 | 过程事件 |
| --- | --- | --- |
| 两个字段都省略 | 内存 | 同一内存实例 |
| 仅提供 Store，且它实现 EventStore | 应用存储 | 同一应用存储 |
| 仅提供 Store，且它未实现 EventStore | 应用存储 | 进程内存，重启后丢失 |
| 显式提供 EventStore | 配置的 Store 或默认内存 | 指定的事件存储 |

### 实现约定

- `Task`、`Run` 查不到数据时返回 `schedule.ErrNotFound`。`List` 按完整用户 ID 精确匹配，稳定分页。`History` 按任务查询，最近开始的运行排在前面。返回独立快照，避免共享可变引用。
- `Ready` 只读，条件见 `Task.ReadyAt`。返回待触发的活动任务、达到结束条件且无在途执行的活动或暂停任务，以及任何状态下租约已过期的任务。自定义存储应持久化 `MaxRuns`、`ExpiresAt`、`ScheduledRunCount`，并在领取任务时原子保存计数。旧记录缺失这些字段时按不限次数、无截止时间、已计 0 次处理。
- `Commit(ctx, next, run, insertRun)` 原子保存任务和可选执行记录。版本 1 创建，更新要求旧版本等于 `next.Version - 1`。`run == nil` 仅修改任务。插入运行时对执行 ID 及任务 ID 与触发标识的组合分别保证唯一，更新时保持这两项身份不变。冲突返回 `schedule.ErrConflict` 并撤销本次全部变更。可用事务或支持原子比较更新的存储实现。
- `Append` 按运行 ID 追加正数递增序号，重复或倒序返回 `schedule.ErrConflict`。恢复执行时首条可见事件的序号可能大于 1。`Events` 按序号升序读取严格大于游标的记录。
- 调度器关闭时不会关闭宿主的存储连接。跨进程恢复完整历史时，任务和事件都需要持久化。

### 验证外部实现

在应用的测试中引入 `github.com/cocoyes/zhizhi-agent-runtime/schedule/storetest`，将示例工厂换成自己的实现。测试会写入样例数据，请为每个工厂提供独立空存储。

```go
func TestStore(t *testing.T) {
    storetest.Run(t, func() schedule.Store { return schedule.NewMemoryStore() })
    storetest.RunEvents(t, func() schedule.EventStore { return schedule.NewMemoryStore() })
}
```

## 调度和恢复

- 默认内存存储在进程退出后丢失。复用同一 Store 可重启调度器。启动时读取到期任务及过期租约，之后默认每秒查询，未来任务和历史按需加载。
- 默认 5 个并发执行位，超时 10 分钟。同一任务不重叠。停机错过的多次触发合并执行一次，手动运行不改变下次计划。暂停和取消影响未来触发。修改任务只影响后续运行。
- 领取任务时原子更新版本并插入唯一触发记录。执行租约到期后标记中断，避免自动重放可能产生外部副作用的操作。宿主仍需为写工具提供幂等性。多个实例共用任务存储时应具有等价的能力和权限。
- 审批暂停后，由宿主核验审批人并调用 `s.Decide(ctx, userID, runID, approved)`。跨进程审批还需配置持久化的 Runtime checkpoint store，并保持工具目录兼容。
- OnEvent 在事件写入后触发，OnResult 在运行状态保存后触发，包括暂停。OnError 接收调度和存储错误。回调同步执行，可能由多个工作线程并发调用。耗时投递请交给业务队列。回调不提供可靠消息投递保证。
- 用 `PersistMetadata` 只保留业务所需字段。Metadata 和记忆使用 JSON 值，精确的大整数 ID 建议用字符串。常见凭据字段会脱敏，自由文本仍可能含隐私。事件记录可见输入、模型回答、工具调用和搜索过程，不存储内部推理。宿主负责访问控制、加密和历史清理，默认不自动删除历史。
