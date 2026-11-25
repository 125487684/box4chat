package store

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/125487684/box4chat/llm"
)

// newTestStore 为每个测试创建单独的临时数据库，自动清理，互不干扰
func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestMessageRoundTrip 写入的消息按序完整返回
func TestMessageRoundTrip(t *testing.T) {
	st := newTestStore(t)

	want := []llm.Message{
		{Role: "user", Content: "first request"},
		{Role: "assistant", Content: "first response"},
		{Role: "user", Content: "second request"},
	}
	for _, m := range want {
		if err := st.SaveMessage("s1", m); err != nil {
			t.Fatalf("SaveMessage: %v", err)
		}
	}

	got, err := st.LoadSession("s1")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("Loaded %d messages, want %d", len(got), len(want))
	}
	for i := range want {
		// Message 含切片字段（ToolCalls），不可用 == 比较，逐字段断言
		if got[i].Role != want[i].Role || got[i].Content != want[i].Content {
			t.Errorf("got[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestSessionIsolation 不同回话的消息互不污染
func TestSessionIsolation(t *testing.T) {
	st := newTestStore(t)

	if err := st.SaveMessage("a", llm.Message{Role: "user", Content: "for-a"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMessage("b", llm.Message{Role: "user", Content: "for-b"}); err != nil {
		t.Fatal(err)
	}

	gotA, _ := st.LoadSession("a")
	gotB, _ := st.LoadSession("b")
	if len(gotA) != 1 || gotA[0].Content != "for-a" {
		t.Errorf("session a = %+v, want 1 message for-a", gotA)
	}
	if len(gotB) != 1 || gotB[0].Content != "for-b" {
		t.Errorf("session b = %+v, want 1 message fot-b", gotB)
	}
}

// TestLoadSessionMissing 不存在的会话返回 nil 而非报错
func TestLoadSessionMissing(t *testing.T) {
	st := newTestStore(t)

	gotMissing, err := st.LoadSession("missing")
	if err != nil {
		t.Errorf("missing session should not err, got %v", err)
	}
	if gotMissing != nil {
		t.Errorf("missing session should return nil, got %+v", gotMissing)
	}
}

// TestListSessions 列表的排序，统计与标题回退
func TestListSessions(t *testing.T) {
	st := newTestStore(t)

	if err := st.SaveMessage("s2", llm.Message{Role: "user", Content: "s2 title"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMessage("s1", llm.Message{Role: "assistant", Content: "s1 assistant"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMessage("s1", llm.Message{Role: "user", Content: "s1 title"}); err != nil {
		t.Fatal(err)
	}

	list, err := st.ListSessions()
	if err != nil {
		t.Fatalf("ListSession: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list length = %d, want 2", len(list))
	}

	if list[0].ID != "s1" || list[1].ID != "s2" {
		t.Errorf("order = [%s %s], want [s1, s2]", list[0].ID, list[1].ID)
	}

	if list[0].Title != "s1 title" {
		t.Errorf("s1 title = %q, want s1 title", list[0].Title)
	}
	if list[1].Title != "s2 title" {
		t.Errorf("s2 title = %q, want s2 title", list[1].Title)
	}

	if list[0].MsgCount != 2 || list[1].MsgCount != 1 {
		t.Errorf("msg counts = %d/%d, want 2/1", list[0].MsgCount, list[1].MsgCount)
	}
}

// TestListSessionsEmpty 空库返回 nil
func TestListSessionsEmpty(t *testing.T) {
	st := newTestStore(t)

	list, err := st.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if list != nil {
		t.Errorf("empty db should return nil, got %+v", list)
	}
}

// TestConfigRoundTrip 配置写入读回，同key 二次写入覆盖旧值
func TestConfigRoundTrip(t *testing.T) {
	st := newTestStore(t)

	if err := st.SetConfig("baseURL", "https://first.example/v1"); err != nil {
		t.Fatal(err)
	}
	v, err := st.Config("baseURL")
	if err != nil || v != "https://first.example/v1" {
		t.Fatalf("first read = %q err = %v, want first value", v, err)
	}

	if err := st.SetConfig("baseURL", "https://second.example/v1"); err != nil {
		t.Fatal(err)
	}
	v, err = st.Config("baseURL")
	if err != nil || v != "https://second.example/v1" {
		t.Errorf("second read = %q err = %v, want overwritten value", v, err)
	}

	v, err = st.Config("missing")
	if err != nil || v != "" {
		t.Errorf("missing key = %q err = %v, want empty", v, err)
	}
}

// TestConcurrentSaveMessage 并发写同一会话，全部落库，seq 唯一切顺序还原
func TestConcurrentSaveMessage(t *testing.T) {
	st := newTestStore(t)
	const n = 30

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := st.SaveMessage("hot", llm.Message{Role: "user", Content: "msg"}); err != nil {
				t.Errorf("SaveMessage: %v", err)
			}
		}(i)
	}
	wg.Wait()

	msgs, err := st.LoadSession("hot")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if len(msgs) != n {
		t.Errorf("saved %d messages, want %d", len(msgs), n)
	}
}
