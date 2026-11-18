package chat

import "sync"

// Sessions 管理多个命名会话，并发安全。
// 持久化将由 store 层替换内部实现，接口保持稳定。
type Sessions struct {
	mu       sync.Mutex
	sessions map[string]*History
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
		s.sessions[id] = h
	}
	return h
}

// Count 返回当前会话数量
func (s *Sessions) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}
