package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

const (
	arkAPIURL = "https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions"
	arkModelId = "ark-code-latest"
)

var client = &http.Client{Timeout: 60 * time.Second}
var history []arkMessage
var historyMu sync.Mutex

// arkMessage 是聊天消息的最小单元，Role 为 user/assistant
// 多轮对话就是这二者交替的列表
type arkMessage struct {
	Role	string `json:"role"`
	Content	string `json:"content"`
}

// arkRequest 对应 char/completion 的请求体
type arkRequest struct {
	Model		string			`json:"model"`
	Messages	[]arkMessage	`json:"messages"`
}

// arkResponse 对应方舟的响应体，只声明用到的字段，JSON中多余字段会被静默忽略
type arkResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// chatRequest 是 /chat 接口的入参
type chatRequest struct {
	Message string `json:"message"`
}

// chatResponse 是 /chat 接口的出参
type chatResponse struct {
	Reply string `json:"reply"`
}

// statusRecorder 包装 http.ResponseWriter，记录 handler 写入的状态吗。
// handler 只能向 w 写，不能从 w 读，想事后知道状态码必须在写入时截获。
type statusRecorder struct {
	http.ResponseWriter // 内嵌，继承 ResponseWriter 的全部方法
	status int
}

// writerHeader 截获状态码的写入，先记下再转发给真正的 w
func (rec *statusRecorder) WriterHeader (code int) {
	rec.status = code
	rec.ResponseWriter.WriteHeader(code)
}

// withLogging 是访问日志中间件按，包装一个handler，记录每个请求的方法，路径，状态码和耗时
func withLogging(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next(rec, r) // 调用真正的handler 并全程计时

		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start))
	}
}

// chatHandler 处理 POST /chat: 解析用户消息，调用模型，返回 JSON 格式回复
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

	apiKey := os.Getenv("ARK_API_KEY")
	if apiKey == "" {
		http.Error(w, "server not configured", http.StatusInternalServerError)
		return
	}

	historyMu.Lock()
	history = append(history, arkMessage{Role: "user", Content: req.Message})
	snapshot := make([]arkMessage, len(history))
	log.Printf("chat: received %q (history=%d)", req.Message, len(snapshot))
	copy(snapshot, history)
	historyMu.Unlock()

	reply, err := arkChat(apiKey, snapshot)
	if err != nil {
		log.Printf("arkChat: %v", err)
		http.Error(w, "model request failed", http.StatusBadGateway)
		return
	}

	historyMu.Lock()
	history = append(history, arkMessage{Role: "assistant", Content: reply})
	hj, mErr := json.Marshal(history)
	historyMu.Unlock()

	if mErr != nil {
		log.Printf("marshal history: %v", mErr)
	} else {
		log.Printf("chat: history: %s", hj)
	}
	
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(chatResponse{Reply: reply}); err != nil {
		log.Printf("encode response: %v", err)
	}
}

// arkChat 发送一轮对话并返回回复文本
func arkChat(apiKey string, messages []arkMessage) (string, error) {
	body, err := postJSON(arkAPIURL, arkRequest{
		Model:		arkModelId,
		Messages:	messages,
	}, map[string]string{
		"Authorization": "Bearer " + apiKey,
	})
	if err != nil {
		return "", fmt.Errorf("ark request: %w", err)
	}

	var resp arkResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("decode ark response: %w", err)
	}
	if len(resp.Choices) == 0 {
		// 完整响应放进错误，方便排查
		return "", fmt.Errorf("empty choices, raw response: %s", body)
	}
	return resp.Choices[0].Message.Content, nil
}

// postJSON 以 JSON 编码 payload 并向 url 发送 POST 请求，返回响应体；
// 非 2xx 状态码视为错误，错误信息包含响应内容
func postJSON(url string, payload any, headers map[string]string) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("unexpected status %d: %s", resp.StatusCode, respBody)
	}

	return respBody, nil
}

func helloHandler(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "Hello, World")
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", withLogging(helloHandler))
	mux.HandleFunc("/chat", withLogging(chatHandler))

	addr := ":8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); nil != err {
		log.Fatal(err)
	}
}
