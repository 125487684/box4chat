package tools

import (
	"fmt"
	"time"

	_ "time/tzdata"

	"github.com/125487684/box4chat/llm"
)

type TimeNow struct{}

func (TimeNow) Decl() llm.Tool {
	return llm.Tool{
		Name: "get_time_now",
		Description: "获取当前的日期、时间和星期。" +
			"当用户询问日期、时间、星期，或任何与'现在/今天/最近'相关的计算时，" +
			"必须调用此工具获取真实时间，严禁自行推测。",
		Parameters: `{"type":"object","properties":{},"required":[]}`,
	}
}

func (TimeNow) Execute(call llm.ToolCall) (string, error) {
	now := time.Now()

	// utc := now.UTC()
	// local := now.Local()

	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return "", fmt.Errorf("load timezone: %w", err)
	}
	cst := now.In(sh)

	return cst.Format("2006-01-02 15:04:05 -0700 MST") + " (" + cst.Format("Monday") + ")", nil
}

// NeedsApproval 时间查询是低风险只读操作，自动执行
func (TimeNow) NeedsApproval() bool { return false }

// Summary 返回本次调用的人类可读摘要
func (TimeNow) Summary(call llm.ToolCall) string {
	return "查询当前日期时间"
}
