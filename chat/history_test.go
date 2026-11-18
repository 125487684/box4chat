package chat

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/125487684/box4chat/llm"
)

// TestAddUserSnapshot 验证单轮追加：快照包含刚写入的消息
func TestAddUserSnapShot(t *testing.T) {
	h := &History{}
	snap := h.AddUser("你好")

	if len(snap) != 1 {
		t.Fatalf("snapshot length = %d, want 1", len(snap))
	}
	if snap[0].Role != "user" || snap[0].Content != "你好" {
		t.Errorf("snapshot[0] = %+v, want role=user content=你好", snap[0])
	}
}

// TestSnapshotIsolation 验证快照是深拷贝：拿到快照后历史继续增长，旧快照不变。
func TestSnapshotIsolation(t *testing.T) {
	h := &History{}
	snap1 := h.AddUser("第一句")
	h.AddUser("第二句")

	if len(snap1) != 1 {
		t.Errorf("old snapshot grew to %d, want 1", len(snap1))
	}
}

// TestConversation 验证多轮交替时消息顺序保持
func TestConversationSequence(t *testing.T) {
	h := &History{}
	h.AddUser("1")
	h.AddAssistant("2")
	snap := h.AddUser("3")

	if len(snap) != 3 {
		t.Fatalf("history length = %d, want 3", len(snap))
	}
	wantRoles := []string{"user", "assistant", "user"}
	for i, role := range wantRoles {
		if snap[i].Role != role {
			t.Errorf("snap[%d].Role = %q, want %q", i, snap[i].Role, role)
		}
	}
}

// TestJSON 验证 JSON() 输出是合法 JSON 且内容完整
func TestJSON(t *testing.T) {
	h := &History{}
	h.AddUser("hi")

	var msgs []llm.Message
	if err := json.Unmarshal([]byte(h.JSON()), &msgs); err != nil {
		t.Fatalf("JSON() is not valid json: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "hi" {
		t.Errorf("JSON() = %s, want one message with content=hi", h.JSON())
	}
}

// TestConcurrentAddUser 并发写入：N 个 goroutine 同时追加，结束后总数必须精确等于 N。
// 单独跑不出问题，必须配合 -race 才有意义——它会在运行时监视每一次内存访问。
func TestConcurrentAddUser(t *testing.T) {
	h := &History{}
	const n = 50

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.AddUser("msg")
		}()
	}
	wg.Wait() // 等待所有 goroutine 结束

	if len(h.messages) != n { // 同包测试，可直接访问未导出字段
		t.Errorf("history length = %d, want %d", len(h.messages), n)
	}
}
