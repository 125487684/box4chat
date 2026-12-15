package tools

import (
	"fmt"

	"github.com/125487684/box4chat/llm"
)

// toolMeta 是所有工具的公共元信息：声明、审批策略、摘要
type toolMeta interface {
	Decl() llm.Tool
	NeedsApproval() bool
	Summary(call llm.ToolCall) string // 本次调用的人类可读摘要（确认卡片显示用）
}

// Tool 可被模型调用。新增工具 = 实现此接口 + 在 Registry 注册；
// NeedsApproval 为 true 时执行前需用户确认
type Tool interface {
	toolMeta
	Execute(call llm.ToolCall) (string, error)
}

// WorkspaceTool 由触碰磁盘的工具实现：执行时收到会话工作区根（files/<sessionID>/）
// 它是安全审计标记：实现此接口 = 触碰磁盘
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
