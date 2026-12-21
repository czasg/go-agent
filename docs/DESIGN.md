# 设计说明

面向维护者：**为什么这么设计**。用法看 [`index.html`](index.html)，这里只讲原则与取舍，不写示例。

## 一句话

ga 是一个上下文管理引擎：循环是载体，值钱的是「一段上下文怎么组装、改写、压缩、派生」。
不做全家桶——provider、审批、MCP 都不进内核。

## 七条必须守住的原则

### 1. 会话不冒充上下文

`ctx` 只管取消与超时，`*Context` 只管会话，两者从不合并。`*Context` 不满足 `context.Context`，
所以「把会话当 ctx 传回去」在编译期就不成立。

代价：provider 每次要用 `s.RunContext()` 拿取消链，`Model` 不能写成教科书的 `Generate(ctx, ...)`。

### 2. 一次 Run 一份快照

`c.Run(...)` 返回 `*RunResult`，是独立值：本次回答、停止原因、轮数、用量、本次新增消息。会话继续跑不会改写它，所以按轮次收集是安全的。

`RunResult` **不持有会话**：续聊靠手里的 `c`，不从结果上找。任何「结果 → 会话」的便捷方法都会让长命的结果对象悄悄变成会话句柄，历史读出来是后来的、不是那一次的——`Added` 就是为此存在的。

### 3. system 长度恒定

`sysSec map[string]string` 按 key 覆盖，绝不 `Append(SystemMessage)` 到历史。

- 静态内容 → `OnStart`，会话创建时写一次
- 动态内容（压缩摘要、工作笔记）→ 每轮覆盖同一个 key
- 历史里的 `RoleSystem` **只来自 `WithHistory` 种子**，运行期不应新增

代价：拼接是每轮现做的。这不是性能问题（一次 `Join`），是**必须的**——system 由会话决定，没有全局可缓存的形态。

### 4. 注入统一结算

`Inject` 不当场写任何东西，只入队。结算（落历史 / 挂请求）统一发生在**下一次模型调用前**，由 `settleStaged` 一次做完。

两个理由：

- **工具是并行跑的**，且调用方可能在别的 goroutine（harness 在 Run 进行中插话）。若在注入那一刻就写历史，历史会停在「`tool_calls` 已发、结果未回」的中间态，provider 会直接拒绝。模型调用前是唯一能保证配对的时点。
- **调用方不需要知道当前跑到哪一步**。工具里、钩子里、另一个线程里，`c.Inject(...)` 都一样安全。

`Scope` 就是「还能活几次请求」，负数表示落历史：

| Scope | 值 | 行为 |
|---|---|---|
| `ScopeHistory` | -1 | 结算时落历史 |
| `ScopeCall` | 1 | 挂下一次请求，不落历史 |
| `ScopeFor(n)` | n | 连续挂接下来 n 次请求 |

代价：注入保量只追加在请求末尾（历史之后），**不能插到历史中间**。想在历史中间放内容，要改历史（`Insert` / `Edit`）。

### 5. 错误分两层

| | 归属 | 出路 |
|---|------|------|
| 业务错误（工具返回 `IsError`）| 模型可知 | 作为消息回给模型，run 继续 |
| 框架错误（hook Fail、panic、模型调用失败）| 引擎不可信 | 终止 run，`StopReason=error` |

`panic` 一律升级为框架错误：状态一致性无法保证，不给模型兜底机会。

### 6. 钩子横向切面，中间件纵向装饰

- **hook**：节点前后各一个时机，用 `Decision{Next, Stop, Fail}` 短路
- **middleware**：包在节点外面（`ToolHandlerMiddleware` / `ModelMiddleware`），管节点内部，重试、限流、缓存都在这层

不进内核的能力（重试、审批、MCP）都落在这两层，内核保持零依赖。

`OnStart` 是唯一的例外：不参与 loop，会话创建时触发一次，panic 会让 `NewContext` 返回错误。它是「静态 system 的正确位置」。

新增时机点之前先问：这件事能不能在已有时机里做完？hook 数量本身是成本，每多一个就多一处并发契约、多一次文档维护。

### 7. 工具和模型对称

```go
type ToolHandler func(c *Context, call *ToolCall) *ToolResult
type Model       interface { Generate(s *Context, req *ModelRequest) ... }
```

两边都收会话。代价：provider 多一行 `ctx := s.RunContext()`，`Model` 不是 Go 教科书式的 `Generate(ctx, ...)`。

## 不做什么

- **不做会话持久化**：`Context` 是内存对象，历史的保存、恢复、跨进程接续都由 harness 自己负责。
  引擎只保证“给你一份可读写的消息列表”，不管它怎么落库。
- **不内置重试 / 限流 / 审批 / MCP**——它们在 `ext/`，按需装配
- **不做「并发上限一个数」**——`MaxParallel` 管同轮工具扇出，`SerialKey` 管同键串行，两件事分开
- **不预支复杂度**——多模态、工具结构化输出这类改动，等真的有需求再做
- **不为整洁而拆结构体**——字段多不是问题，一个类型承担多个身份才是

## 已知代价

- **压缩必然让前缀缓存全失效**：历史被改写、摘要被替换，从第二条消息起前缀就变了。
  这是压缩的固有代价，压缩带来的 token 节省远大于这一次的缓存损失。
- **动态 system 内容会拖累缓存**：system 是请求的开头，它一变，后面整段消息的前缀缓存全失效。
  每轮都变的内容用 `ScopeCall` 放到请求尾部。
- **`Emitter` 是同步的**：工具在 goroutine 里直接调用，回调慢了会阻塞工具。
  流式 UI 用 `RunAsync`（事件走 256 缓冲通道）。
- **`Model` 收 `*Context` 理论上能改历史**：与工具处理器同等越权，靠自律与 code review。
- **工具中间件在装配期构建一次**：工厂带状态（限流计数），不能重复调用；
  所以只在 `Add`/`UseFor`/`Remove`/`Replace` 之后重建（`freeze`）。
- **`Agent` 的「构建后只读」是约定，不是约束**：`Tools` / `Hooks` / `Emitter` 仍是导出字段，
  `ToolBox.Add` / `UseFor` 运行期可调，`RunAsync` 会临时替换 `Context.emitter`。
  多会话并发 Run 靠使用方自律。

## 当前实现清单

```
agent.go     装配与 Run/NewContext
context.go   会话本体 + ctx 桥接
history.go   历史读写与视图
result.go    RunResult + Snapshot
loop.go      循环、模型调用、工具调度
dispatch.go  钩子派发（唯一）
tool.go      ToolBox、中间件、SerialKey 分组
runasync.go  异步 Run
hooks.go     Hooks 结构
```
