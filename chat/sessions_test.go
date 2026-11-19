package chat

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
)

// TestGetCreatesOnFirstAccess 首次访问创建空会话，再次访问返回同一个
func TestGetCreatesOnFirstAccess(t *testing.T) {
	s := &Sessions{}
	h1 := s.Get("a")
	if len(h1.messages) != 0 {
		t.Errorf("new session should be empty, got %d messages", len(h1.messages))
	}
	h1.AddUser("hi")

	h2 := s.Get("a") // 取同一个会话
	if h2 != h1 {
		t.Error("Get should return the same History for the same id")
	}
	if len(h2.messages) != 1 {
		t.Errorf("message should persist in session, got %d", len(h2.messages))
	}
}

// TestGetIndependentSessions 不同 id 之间会话相互隔离
func TestGetIndependentSession(t *testing.T) {
	s := &Sessions{}
	hA := s.Get("a")
	hA.AddUser("a-first")

	hB := s.Get("b")
	if len(hB.messages) != 0 {
		t.Errorf("session b should be independent, got %d messages", len(hB.messages))
	}
	if hA == hB {
		t.Error("different ids should map to different History")
	}
}

// TestConcurrentGet 并发 Get 请求同一 id，返回同一个History（map 竞争面）
func TestConcurrentGet(t *testing.T) {
	s := &Sessions{}
	const n = 50
	results := make([]*History, n)

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = s.Get("some-id")
		}(i)
	}
	wg.Wait()

	for i, h := range results {
		if h != results[0] {
			t.Fatalf("results[%d] differs from results[0]", i)
		}
	}
	if s.Count() != 1 {
		t.Errorf("Count = %d, want 1", s.Count())
	}
}

// TestGetRestoresFromStore store 有历史时，新会话对象应该有旧消息
func TestGetRestoresFromStore(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveMessage("s1", llm.Message{Role: "user", Content: "old"}); err != nil {
		t.Fatal(err)
	}

	s := NewSessions(st)
	h := s.Get("s1")
	if len(h.messages) != 1 || h.messages[0].Content != "old" {
		t.Errorf("restored %d messages, want 1 with old", len(h.messages))
	}
}
