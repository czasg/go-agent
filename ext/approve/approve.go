package approve

import (
	"context"

	ga "github.com/czasg/go-agent"
)

type Decision struct {
	Approved bool
	Reason   string
}

type Approver interface {
	Approve(ctx context.Context, call *ga.ToolCall) (Decision, error)
}

// Middleware 在工具执行前插入一道人工审批，拒绝时不调用工具，只把拒绝原因当作业务错误
// 回给模型，让模型自己换个做法。适用于删文件、改配置、执行命令这类不可逆操作。
//
// 审批范围用 ToolBox 控制，不要给所有工具都挂：
//
//	type cliApprover struct{}
//
//	func (cliApprover) Approve(ctx context.Context, call *ga.ToolCall) (approve.Decision, error) {
//		fmt.Printf("%s %s\n允许执行？(y/N) ", call.Name, call.Arguments)
//		var s string
//		fmt.Scanln(&s)
//		return approve.Decision{Approved: s == "y", Reason: "用户选择不执行"}, nil
//	}
//
//	a := ga.New(
//		ga.WithModel(m),
//		ga.WithTools(terminal, readFile),
//	)
//	a.Tools.UseFor([]string{"terminal"}, approve.Middleware(cliApprover{}))
//
// 传 nil 时中间件原样放行，可在配置里关掉审批而不用改装配代码。
// Approve 返回 error 时以 IsError 结果回给模型，run 继续，模型可换个做法再试。
func Middleware(a Approver) ga.ToolHandlerMiddleware {
	return func(next ga.ToolHandler, t *ga.Tool) ga.ToolHandler {
		if a == nil {
			return next
		}
		return func(c *ga.Context, call *ga.ToolCall) *ga.ToolResult {
			d, err := a.Approve(c.RunContext(), call)
			if err != nil {
				return ga.Err(err)
			}
			if !d.Approved {
				if d.Reason != "" {
					return ga.Result("用户拒绝执行此操作: " + d.Reason)
				}
				return ga.Result("用户拒绝执行此操作")
			}
			return next(c, call)
		}
	}
}
