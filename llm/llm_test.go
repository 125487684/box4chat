package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newTestServer 起一个假上游，handler 返回响应体
func newTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close) // 测试结束自动关停
	return srv
}

// writeSSE 按 SSE 帧格式输出若干事件
func writeSSE(w http.ResponseWriter, events ...string) {
	for _, ev := range events {
		w.Write([]byte("data: " + ev + "\n\n"))
	}
}

// TestChatStreamNormal 验证完整拼接和增量回调
func TestChatStreamNormal(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w,
			`{"choices":[{"delta":{"content":"hello"}}]}`,
			`{"choices":[{"delta":{"content":"world"}}]}`,
			`[DONE]`,
		)
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	var deltas []string
	full, err := c.ChatStream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(d string) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if full != "helloworld" {
		t.Errorf("full = %q, want %q", full, "helloworld")
	}
	if len(deltas) != 2 || deltas[0] != "hello" || deltas[1] != "world" {
		t.Errorf("deltas = %q, want [hello world]", deltas)
	}
}

// TestChatStreamIgnoreNoise 混入空行/无前缀行
func TestChatStreamIgnoreNoise(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("\n: commit line\n"))
		writeSSE(w, `{"choices":[{"delta":{"content":"ok"}}]}`, `[DONE]`)
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	full, err := c.ChatStream(context.Background(), nil, func(string) {})
	if err != nil || full != "ok" {
		t.Errorf("full=%q err=%v, want ok nil", full, err)
	}
}

// TestChatStreamBadJSON 坏 JSON 报错
func TestChatStreamBadJSON(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, `{invalid}`, `[DONE]`)
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	_, err := c.ChatStream(context.Background(), nil, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "decode stream event") {
		t.Errorf("err = %v, want decode stream event", err)
	}
}

// TestChatStreamUpstream401 上游拒绝错误时携带状态信息
func TestChatStreamUpstream401(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	_, err := c.ChatStream(context.Background(), nil, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v, want mention 401", err)
	}
}

// TestVerifyOK 合法响应通过
func TestVerifyOK(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	if err := c.Verify(context.Background()); err != nil {
		t.Errorf("Verify = %v, want nil", err)
	}
}

// TestVerifyMalformed 如果状态码 200 但不是对话响应，必须返回 kindMalFormed
func TestVerifyMalformed(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"hello":"world"}`))
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	err := c.Verify(context.Background())
	var ve *VerifyError
	if !errors.As(err, &ve) || ve.Kind != KindMalformed {
		t.Errorf("err = %v, want VerifyError KindMalformed", err)
	}
}

// TestVerifyUpstreamStatus 401
func TestVerifyUpstreamStatus(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad key", http.StatusUnauthorized)
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")

	err := c.Verify(context.Background())
	var ve *VerifyError
	if !errors.As(err, &ve) || ve.Kind != KindUpstream || ve.Status != 401 {
		t.Fatalf("err = %v, want KindUpstream 401", err)
	}
	if !strings.Contains(ve.Detail, "bad key") {
		t.Errorf("Detail = %q, want contain upstream body", ve.Detail)
	}
}

// TestVerifyTimeout 超时归入 kindNetWork, 测试时超时配置 50ms
func TestVerifyTimeout(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond) // 故意超时
	})
	c := NewClient(srv.URL, "fake-key", "fake-model")
	c.verifyTimeout = 50 * time.Millisecond

	start := time.Now()
	err := c.Verify(context.Background())
	if time.Since(start) > 150*time.Millisecond {
		t.Errorf("Verify took %s, want 50ms", time.Since(start))
	}
	var ve *VerifyError
	if !errors.As(err, &ve) || ve.Kind != KindNetwork {
		t.Errorf("err = %v, want KindNetwork", err)
	}
}
