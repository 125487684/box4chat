package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/125487684/box4chat/llm"
)

// Note 是工作区笔记工具：把文本写入工作区。
// 写操作是敏感操作（NeedsApproval=true），执行前必须过用户确认。
type Note struct{}

// Decl 返回工具声明
func (Note) Decl() llm.Tool {
	return llm.Tool{
		Name:        "write_note",
		Description: "将一段文本保存为工作区笔记文件。当用户要求记录、保存信息时调用。",
		Parameters: `{"type":"object","properties":` +
			`{"note":{"type":"string","description":"要保存的笔记内容"}},"required":["note"]}`,
	}
}

// NeedsApproval 写操作是敏感操作，必须用户确认
func (Note) NeedsApproval() bool { return true }

// Summary 把调用参数翻译为人类可读摘要：提取笔记正文
func (Note) Summary(call llm.ToolCall) string {
	var args struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return "" // 解析失败退回空串，卡片会回退显示原始参数
	}
	return "保存笔记：" + args.Note
}

// ExecuteIn 校验内容并写入会话工作区（实现 WorkspaceTool）
func (n Note) ExecuteIn(workspace string, call llm.ToolCall) (string, error) {
	var args struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return "", fmt.Errorf("parse arguments: %w", err)
	}
	if strings.TrimSpace(args.Note) == "" {
		return "", fmt.Errorf("note is required")
	}
	const maxNote = 10 * 1024
	if len(args.Note) > maxNote {
		return "", fmt.Errorf("note too large: %d bytes (max %d)", len(args.Note), maxNote)
	}

	if err := os.MkdirAll(workspace, 0o755); err != nil { // 惰性创建：首次使用文件工具时
		return "", fmt.Errorf("create workspace: %w", err)
	}
	name := "note-" + time.Now().Format("20060102-150405") + ".txt"
	path := filepath.Join(workspace, name)
	if err := os.WriteFile(path, []byte(args.Note), 0o644); err != nil {
		return "", fmt.Errorf("write file: %w", err)
	}
	return fmt.Sprintf("note saved: %s (%d bytes)", name, len(args.Note)), nil
}
