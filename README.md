<p align="center">
  <img src="docs/logo.svg" width="220" alt="go-agent">
</p>

<h1 align="center">go-agent</h1>

<p align="center">
  <a href="https://pkg.go.dev/github.com/czasg/go-agent"><img src="https://pkg.go.dev/badge/github.com/czasg/go-agent.svg" alt="Go Reference"></a>
  <img src="https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.24+">
  <img src="https://img.shields.io/badge/dependencies-0-brightgreen" alt="零依赖">
</p>

go-agent（简称 ga）是一个专注上下文工程的智能体开发引擎。

ga 的设计理念：上下文工程不应只由 harness 层承担，引擎层也应尽量提供底层能力，降低上层实现上下文策略的成本。

- **注入**：`Inject` 入队，模型调用前统一结算；`ScopeCall` 只活下一次请求、`ScopeFor(n)` 活 n 次，`ScopeHistory` 落历史
- **组装**：system 按 section 覆盖，静态段写一次、动态段每轮替换，不越接越长
- **改写**：`Update` / `Edit` / `RemoveWhere` 截断、修剪、纠错，Run 与轮边界自动重算
- **压缩**：`Rounds` 按轮切分、`Tokens` 锚定真实用量估算，摘要写回 section
- **派生**：`Child` 子会话、`WithHistory` 种子历史
- **钩子**：Run / 轮 / 模型 / 工具调用前后，直到停止判定与错误处理，`Decision{Next, Stop, Fail}` 短路
- **事件**：模型交互全流程时序事件，用量按轮 / Run / 会话三级记账

## 安装

```bash
go get github.com/czasg/go-agent
```

Go 1.24+，核心零依赖，只用标准库。

## 上手

```go
model := openai.New(openai.Config{
	APIKey: os.Getenv("OPENAI_API_KEY"),
	Model:  "gpt-4.1",
})

a := ga.New(
	ga.WithModel(model),
	ga.WithInstruction("你是一个简洁的助手。"),
	ga.WithHooks(ga.Hooks{}.
		OnStart(func(c *ga.Context) {
			c.SetSystemSection("env", "# 运行环境\n操作系统："+runtime.GOOS)
		}).
		OnTurnStart(func(c *ga.Context) ga.Decision {
			c.InjectText(ga.RoleUser, "[提醒] 回答控制在两句话内。", ga.ScopeCall)
			return ga.Next()
		}),
	),
)

c := a.NewContext()
r, err := c.Run(context.Background(), ga.UserMessage("北京今天多少度？"))
fmt.Println(r.Text())

// 同一条会话再 Run，就是续聊
r, err = c.Run(context.Background(), ga.UserMessage("再总结一下"))
fmt.Println(r.Text())

// 只跑一次、不打算续聊：a.Run(ctx, msg) 是新开会话的简写
```

两个概念要分清：

- **`Context` 是一条会话**：历史、注入、用量。`a.NewContext()` 建一条，`c.Run(ctx, input...)` 推进，可反复 Run。
- **`RunResult` 是一次 Run 的快照**：本次回答、停止原因、轮数、用量、新增消息。会话继续往下跑不会改写它，所以按轮次收集是安全的。

```go
var results []*ga.RunResult
for _, q := range questions {
	res, _ := c.Run(ctx, ga.UserMessage(q))
	results = append(results, res)   // 各自独立
}
```

`ctx` 只承担取消与超时，每次 Run 都可以换一个；它不会被存进会话。中间可以发生任意多轮模型调用与工具执行，上层的观测、介入、改写都挂在事件、钩子、上下文这三处。

## 文档

完整能力——初始化、上下文改写、工具、钩子、中间件、扩展包——见 [完整文档](docs/index.html)。

## License

MIT
