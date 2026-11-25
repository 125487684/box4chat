package tools

import (
	"fmt"
	"math/rand"

	"github.com/125487684/box4chat/llm"
)

// Dice 是掷骰子工具（MVP 用它打通 agent 循环）
type Dice struct{}

// Decl 返回工具声明：无参数
func (Dice) Decl() llm.Tool {
	return llm.Tool{
		Name:        "roll_dice",
		Description: "掷一个六面骰子，返回 1-6 的随机点数",
		Parameters:  `{"type":"object","properties":{},"required":[]}`,
	}
}

// Execute 掷骰并返回 JSON 结果
func (Dice) Execute(call llm.ToolCall) (string, error) {
	return fmt.Sprintf(`{"result": %d}`, rand.Intn(6)+1), nil
}
