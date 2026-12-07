package tools

import (
	"fmt"

	"github.com/125487684/box4chat/llm"
)

// toolMeta 是所有工具的公共元信息：协议声明、审批策略、人类可读摘要。
// Registry 的存储与注册都以它为单位；执行形态（Execute / ExecuteIn）由分发时断言决定。
type toolMeta interface {
	Decl() llm.Tool
	NeedsApproval() bool
	Summary(call llm.ToolCall) string // 本次调用的人类可读摘要（确认卡片显示用）
}

// Tool 是一个可被模型调用的工具：协议声明 + 执行逻辑。
// 新增工具 = 实现此接口 + 在 Registry 注册，两步。
// NeedsApproval 为 true 的工具，执行前必须经过用户确认（人类门禁）。
// Summary 面向人类（确认卡片），Decl 面向模型（协议声明）——同一工具的两张脸。
type Tool interface {
	toolMeta
	Execute(call llm.ToolCall) (string, error)
}

// WorkspaceTool 是文件类工具的扩展接口：实现它的工具在执行时
// 收到本次调用的会话工作区根目录（files/<sessionID>/）。
// 它同时是安全审计标记：实现此接口 = 此工具会触碰磁盘。
// 与 Tool 并列而非嵌套——workspace 工具不必再实现一个用不上的 Execute。
type WorkspaceTool interface {
	toolMeta
	// ExecuteIn 在指定会话工作区内执行本次调用
	ExecuteIn(workspace string, call llm.ToolCall) (string, error)
}

// Registry 管理全部已注册工具，提供声明枚举与按名分发
type Registry struct {
	byName map[string]toolMeta
}

// NewRegistry 创建空注册表
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]toolMeta)}
}

// Register 注册一个工具；同名后注册覆盖前者
func (r *Registry) Register(t toolMeta) {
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

// Execute 按名称分发；未知工具返回错误
// 需要工作区的工具传入会话目录
func (r *Registry) Execute(workspace string, call llm.ToolCall) (string, error) {
	t, ok := r.byName[call.Name]
	if !ok {
		return "", fmt.Errorf("unknown tool: %s", call.Name)
	}
	if wt, ok := t.(WorkspaceTool); ok {
		return wt.ExecuteIn(workspace, call)
	}
	if tl, ok := t.(Tool); ok {
		return tl.Execute(call)
	}
	return "", fmt.Errorf("tool %s has no executable form", call.Name) // 只注册了元信息、没有执行体的工具
}

// Get 按名称返回工具元信息，供执行前查询审批策略等
func (r *Registry) Get(name string) (toolMeta, bool) {
	t, ok := r.byName[name]
	return t, ok
}
