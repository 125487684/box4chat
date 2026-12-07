package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
)

// confirmTimeout 是用户确认卡片的等待时长；0 表示永久等待
// （仅用户响应或关闭页面可结束；HTTP 层无超时，流式请求可无限挂起）
const confirmTimeout = 0 * time.Second

// chatRequest 是 /chat 接口的入参
type chatRequest struct {
	Message   string `json:"message"`
	SessionID string `json:"sessionId,omitempty"` // 不带则由服务端新建
}

// deltaEvent 是 /chat 下行 SSE 事件的负载
type deltaEvent struct {
	Delta string `json:"delta"`
}

// statusEvent 是 /chat 下行的工具执行状态事件
type statusEvent struct {
	Status string `json:"status"`
}

// confirmEvent 是 /chat 下行的用户确认请求事件
type confirmEvent struct {
	ID      string `json:"id"`
	Tool    string `json:"tool"`
	Summary string `json:"summary"` // 人类可读摘要（工具 Summary 生成）
	Args    string `json:"args"`    // 原始调用参数（审计用，details 展开）
}

// chatHandler 处理 POST /chat：解析用户消息，流式调用模型并转发增量
func chatHandler(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Message == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}

	// 请求不带 id， 新建
	id := req.SessionID
	if id == "" {
		id = newSessionID()
	}
	if !validSessionID(id) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	trace := traceFrom(r.Context())
	hist := chatSessions.Get(id)
	// 本会话的工作区根目录
	sessionWS := filepath.Join(filesRoot, id)

	// 取引用加锁读：客户端可能被 /config 热替换，nil 表示尚未配置
	llmMu.Lock()
	client := llmClient
	llmMu.Unlock()
	if client == nil {
		http.Error(w, "llm client not configured", http.StatusServiceUnavailable)
		return
	}

	snapshot := hist.AddUser(req.Message)
	if err := chatSessions.SaveMessage(id, llm.Message{Role: "user", Content: req.Message}); err != nil {
		slog.Error("save user msg failed", "trace", trace, "session", id, "err", err)
	}
	// 隐私纪律：Info 只记索引（长度+前缀），全文在 Debug 和数据库
	slog.Info("chat received",
		"trace", trace, "session", id,
		"msgLen", len(req.Message),
		"prefix", truncate(req.Message, 30),
		"historyLen", len(snapshot))
	slog.Debug("chat received full",
		"trace", trace, "session", id, "content", req.Message)

	flusher, ok := w.(http.Flusher) // 类型断言，这层 w 支持即时推送吗
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Session-id", id) // 元信息走响应头，不污染 SSE 事件流

	// 系统提示词
	weekday := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[int(time.Now().Weekday())]
	systemPrompt := "你是 box4chat 的助手，回答简洁准确。回答时引用工具返回的结果，不要自行编造数据" +
		"当前日期时间：" + time.Now().Format("2006-01-02 15:04") + " " + weekday + "。"
	reply, err := client.ChatWithTools(r.Context(), snapshot,
		systemPrompt,
		toolRegistry.Decls(), func(call llm.ToolCall) (string, error) {
			// 审批策略：需要确认的工具先过用户门禁（人类门禁层）
			if tool, ok := toolRegistry.Get(call.Name); ok && tool.NeedsApproval() {
				confirmID, ch := confirms.newConfirm()
				summary := tool.Summary(call)
				if summary == "" {
					summary = truncate(call.Arguments, 50) // 工具未提供摘要时回退原始参数
				}
				slog.Info("confirmation requested", "trace", trace, "session", id,
					"tool", call.Name, "confirmID", confirmID)
				if ev, err := json.Marshal(struct {
					Confirm confirmEvent `json:"confirm"` // 外层包裹：前端按 obj.confirm 识别确认事件
				}{Confirm: confirmEvent{
					ID:      confirmID,
					Tool:    call.Name,
					Summary: summary,
					Args:    call.Arguments, // 全量下发，截断权在前端
				}}); err == nil {
					fmt.Fprintf(w, "data: %s\n\n", ev)
				}
				flusher.Flush()

				approved, reason := confirms.wait(r.Context(), confirmID, ch, confirmTimeout)
				if !approved {
					slog.Warn("confirmation denied", "trace", trace, "session", id,
						"tool", call.Name, "reason", reason)
					return "", fmt.Errorf("user did not approve tool execution (%s)", reason)
				}
				slog.Info("confirmation approved", "trace", trace, "session", id,
					"tool", call.Name)
			}
			slog.Info("tool call", "trace", trace, "session", id,
				"tool", call.Name, "args", truncate(call.Arguments, 50))
			result, err := toolRegistry.Execute(sessionWS, call)
			slog.Info("tool result", "trace", trace, "session", id,
				"tool", call.Name, "result", truncate(result, 100), "err", err)
			return result, err
		},
		func(delta string) {
			if ev, err := json.Marshal(deltaEvent{Delta: delta}); err == nil {
				fmt.Fprintf(w, "data: %s\n\n", ev)
			}
			flusher.Flush()
		},
		func(status string) {
			if ev, err := json.Marshal(statusEvent{Status: status}); err == nil {
				fmt.Fprintf(w, "data: %s\n\n", ev)
			}
			flusher.Flush()
		})
	if err != nil {
		slog.Error("chat stream failed", "trace", trace, "session", id, "err", err)
		fmt.Fprint(w, "data: [ERROR]\n\n") // 以事件形式告知下游失败
		flusher.Flush()
		return // 不把残缺回复写进历史
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()

	hist.AddAssistant(reply)
	if err := chatSessions.SaveMessage(id, llm.Message{Role: "assistant", Content: reply}); err != nil {
		slog.Error("save assistant msg failed", "trace", trace, "session", id, "err", err)
	}
	slog.Debug("session history", "trace", trace, "session", id, "history", hist.JSON())
}

// confirmRequest 是 /tool/confirm 接口的入参
type confirmRequest struct {
	ID       string `json:"id"`
	Approved bool   `json:"approved"`
}

// confirmHandler 接收浏览器回传的用户决定
func confirmHandler(w http.ResponseWriter, r *http.Request) {
	var req confirmRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if !confirms.resolve(req.ID, req.Approved) {
		http.Error(w, "unknown confirmation id", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}

// sessionsHandler 返回全部会话列表
func sessionsHandler(w http.ResponseWriter, r *http.Request) {
	list, err := appStore.ListSessions()
	if err != nil {
		slog.Error("list sessions failed", "err", err)
		http.Error(w, "load sessions failed", http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []store.SessionInfo{} // 空列表序列化为 [] 而非 null
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(list)
}

// sessionMessagesHandler 返回指定会话的全部消息
func sessionMessagesHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	msgs, err := appStore.LoadSession(id)
	if err != nil {
		slog.Error("load session failed", "session", id, "err", err)
		http.Error(w, "load messages failed", http.StatusInternalServerError)
		return
	}
	if msgs == nil {
		msgs = []llm.Message{}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(msgs)
}
