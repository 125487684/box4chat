package chat

import (
	"log/slog"
	"sync"

	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
)

// Sessions 管理多个命名会话，并发安全。
// 持久化将由 store 层替换内部实现，接口保持稳定。
type Sessions struct {
	mu       sync.Mutex
	sessions map[string]*History
	store    *store.Store
}

// NewSessions 创建带持久化的会话管理器
func NewSessions(st *store.Store) *Sessions {
	return &Sessions{sessions: make(map[string]*History), store: st}
}

// Get 返回指定会话；不存在时创建空会话。
// id 由服务端生成。
func (s *Sessions) Get(id string) *History {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = make(map[string]*History)
	}
	h, ok := s.sessions[id]
	if !ok {
		h = &History{}
		if s.store != nil {
			msgs, err := s.store.LoadSession(id)
			if err != nil {
				slog.Error("load session failed", "session", id, "err", err) // 读失败降级为空会话，不阻塞
			} else {
				h.messages = msgs
			}
		}
		s.sessions[id] = h
	}
	return h
}

// SaveMessage 将一条消息持久化保存
func (s *Sessions) SaveMessage(id string, msg llm.Message) error {
	s.mu.Lock()
	st := s.store
	s.mu.Unlock()
	if st == nil {
		return nil
	}
	return st.SaveMessage(id, msg)
}

// Count 返回当前会话数量
func (s *Sessions) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}
