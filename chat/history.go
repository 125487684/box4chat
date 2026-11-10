package chat

import (
	"encoding/json"
	"sync"

	"github.com/125487684/box4chat/llm"
)

// History 维护单个会话的消息历史，内部用互斥锁保证并发安全。
// 锁完全封装在类型内部，调用方无法绕过。
type History struct {
	mu       sync.Mutex
	messages []llm.Message
}

// AddUser 追加一条用户消息，并返回追加后全量历史的快照。
// 追加与快照在同一临界区内完成；快照是深拷贝，锁外可安全使用。
func (h *History) AddUser(content string) []llm.Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, llm.Message{Role: "user", Content: content})
	snapshot := make([]llm.Message, len(h.messages))
	copy(snapshot, h.messages)
	return snapshot
}

// AddAssistant 追加一条模型回复
func (h *History) AddAssistant(content string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, llm.Message{Role: "assistant", Content: content})
}

// JSON 返回全量历史的紧凑 JSON，用于日志
func (h *History) JSON() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, _ := json.Marshal(h.messages)
	return string(b)
}
