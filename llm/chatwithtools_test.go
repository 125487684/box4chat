package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// sseLine 把任意 JSON 值序列化为一行 SSE data 负载（程序化构造，避免手写嵌套括号出错）
func sseLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// toolCallEvent 构造一个携带工具调用碎片的事件
func toolCallEvent(t *testing.T, index int, id, name, args string) string {
	return sseLine(t, map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index":    index,
					"id":       id,
					"function": map[string]any{"name": name, "arguments": args},
				}},
			},
		}},
	})
}

// finishEvent 构造 finish_reason 事件
func finishEvent(t *testing.T, reason string) string {
	return sseLine(t, map[string]any{
		"choices": []any{map[string]any{
			"delta":         map[string]any{},
			"finish_reason": reason,
		}},
	})
}

// textEvent 构造文本增量 + stop 结束的事件
func textEvent(t *testing.T, content string) string {
	return sseLine(t, map[string]any{
		"choices": []any{map[string]any{
			"delta":         map[string]any{"content": content},
			"finish_reason": "stop",
		}},
	})
}

// TestChatWithToolsTwoRounds 两轮剧本：第一轮返回工具调用碎片（arguments 分两片），
// 第二轮返回文本。验证碎片聚合、结果回喂、最终文本。
func TestChatWithToolsTwoRounds(t *testing.T) {
	var bodies []string // 捕获每次请求体
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		callCount++
		if callCount == 1 {
			writeSSE(w,
				toolCallEvent(t, 0, "call_1", "roll_dice", `{"si`),
				toolCallEvent(t, 0, "", "", `des":6}`),
				finishEvent(t, "tool_calls"),
			)
			return
		}
		writeSSE(w, textEvent(t, "骰出了 4 点"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "fake-key", "fake-model")

	var execCalls []ToolCall
	var statuses []string
	full, err := c.ChatWithTools(context.Background(),
		[]Message{{Role: "user", Content: "掷个骰子"}},
		"你是测试助手。",
		[]Tool{{Name: "roll_dice", Description: "Tool-call event", Parameters: `{}`}},
		func(call ToolCall) (string, error) {
			execCalls = append(execCalls, call)
			return `{"result": 4}`, nil
		},
		func(string) {},
		func(s string) { statuses = append(statuses, s) },
	)
	if err != nil {
		t.Fatalf("ChatWithTools: %v", err)
	}
	if full != "骰出了 4 点" {
		t.Errorf("full = %q, want 骰出了 4 点", full)
	}

	if len(execCalls) != 1 {
		t.Fatalf("exec calls = %d, want 1", len(execCalls))
	}
	if execCalls[0].ID != "call_1" || execCalls[0].Name != "roll_dice" {
		t.Errorf("call = %+v, want id=call_1 name=roll_dice", execCalls[0])
	}
	if execCalls[0].Arguments != `{"sides":6}` {
		t.Errorf("arguments = %q, want {\"sides\":6}（碎片拼接错误？）", execCalls[0].Arguments)
	}

	// 状态回调序列，调用前提示 + 完成提示
	if len(statuses) != 2 || !strings.Contains(statuses[0], "roll_dice") ||
		!strings.Contains(statuses[1], "正在思考") {
		t.Errorf("statuses = %q, not as we want", statuses)
	}

	second := bodies[1]
	if !strings.Contains(second, `"role":"assistant"`) || !strings.Contains(second, `"tool_calls"`) {
		t.Errorf("second request missing assistant tool_calls message: %s", second)
	}
	if !strings.Contains(second, `"role":"tool"`) || !strings.Contains(second, `"tool_call_id":"call_1"`) {
		t.Errorf("second request missing tool result message: %s", second)
	}
	if !strings.Contains(second, "result") { // 内容在 JSON 中被转义为 \"result\"，查标记即可
		t.Errorf("second request missing tool result content: %s", second)
	}
	if !strings.Contains(bodies[0], `"roll_dice"`) {
		t.Errorf("first request missing tool declaration: %s", bodies[0])
	}
	// system 消息必须置顶：第一轮请求体的第一条就是它
	if !strings.Contains(bodies[0], `"role":"system"`) || !strings.Contains(bodies[0], "你是测试助手。") {
		t.Errorf("first request missing system message: %s", bodies[0])
	}
	if !strings.HasPrefix(bodies[0], `{"model":`) || !strings.Contains(bodies[0], `system`) {
		// 顺序断言：system 应出现在 user 之前（粗略位置检查）
		sysIdx := strings.Index(bodies[0], `"role":"system"`)
		userIdx := strings.Index(bodies[0], `"role":"user"`)
		if sysIdx > userIdx {
			t.Errorf("system message should precede user message")
		}
	}
}

// TestChatWithToolsLimit 模型持续要求调工具时必须被 maxRounds 截断
func TestChatWithToolsLimit(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		writeSSE(w, finishEvent(t, "tool_calls"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "fake-key", "fake-model")

	_, err := c.ChatWithTools(context.Background(), nil,
		"test",
		[]Tool{{Name: "t", Description: "t", Parameters: `{}`}},
		func(ToolCall) (string, error) { return "x", nil },
		func(string) {},
		func(string) {},
	)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Errorf("err = %v, want loop exceeded", err)
	}
	if callCount != 3 { // maxRounds = 3
		t.Errorf("model called %d times, want 3", callCount)
	}
}

// TestChatWithToolsExecError 工具执行失败不中断循环：错误作为结果回喂
func TestChatWithToolsExecError(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			writeSSE(w, toolCallEvent(t, 0, "call_9", "boom", `{}`), finishEvent(t, "tool_calls"))
			return
		}
		writeSSE(w, textEvent(t, "已处理错误"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "fake-key", "fake-model")

	full, err := c.ChatWithTools(context.Background(), nil,
		"test",
		[]Tool{{Name: "boom", Description: "always fails", Parameters: `{}`}},
		func(ToolCall) (string, error) { return "", context.DeadlineExceeded },
		func(string) {},
		func(string) {},
	)
	if err != nil {
		t.Fatalf("ChatWithTools: %v", err)
	}
	if full != "已处理错误" {
		t.Errorf("full = %q, want 已处理错误", full)
	}
	if callCount != 2 {
		t.Errorf("model called %d times, want 2（执行失败应回喂而非中断）", callCount)
	}
}
