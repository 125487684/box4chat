package tools

import (
	"fmt"

	"github.com/125487684/box4chat/llm"
)

// Tool 是一个可被模型调用的工具：协议声明 + 执行逻辑。
// 新增工具 = 实现此接口 + 在 Registry 注册，两步。
// NeedsApproval 为 true 的工具，执行前必须经过用户确认（人类门禁）。
// Summary 面向人类（确认卡片），Decl 面向模型（协议声明）——同一工具的两张脸。
type Tool interface {
	Decl() llm.Tool
	NeedsApproval() bool
	Summary(call llm.ToolCall) string // 本次调用的人类可读摘要（确认卡片显示用）
	Execute(call llm.ToolCall) (string, error)
}

// Registry 管理全部已注册工具，提供声明枚举与按名分发
type Registry struct {
	byName map[string]Tool
}

// NewRegistry 创建空注册表
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Tool)}
}

// Register 注册一个工具；同名后注册覆盖前者
func (r *Registry) Register(t Tool) {
	r.byName[t.Decl().Name] = t
}

// Decls 返回全部工具的协议声明
func (r *Registry) Decls() []llm.Tool {
	out := make([]llm.Tool, 0, len(r.byName))
	for _, t := range r.byName {
		out = append(out, t.Decl())
	}
	return out
}

// Execute 按名称分发；未知工具返回错误（模型幻觉出未注册工具时走这里）
func (r *Registry) Execute(call llm.ToolCall) (string, error) {
	t, ok := r.byName[call.Name]
	if !ok {
		return "", fmt.Errorf("unknown tool: %s", call.Name)
	}
	return t.Execute(call)
}

// Get 按名称返回工具实例，供执行前查询审批策略等元信息
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.byName[name]
	return t, ok
}
