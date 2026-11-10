package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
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
	Stream		bool			`json:"stream,omitempty"`	// omitempty: false时不出现在json中
}

// arkResponse 对应方舟的响应体，只声明用到的字段，JSON中多余字段会被静默忽略
type arkResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// arkResponse 的流式形态
type arkStreamEvent struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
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

// statusRecorder 包装 http.ResponseWriter，记录 handler 写入的状态码。
// handler 只能向 w 写，不能从 w 读，想事后知道状态码必须在写入时截获。
type statusRecorder struct {
	http.ResponseWriter // 内嵌，继承 ResponseWriter 的全部方法
	status int
}

// Flush 转发给内层 ResponseWriter，否则流式推送会被中间件这层缓冲住
func (rec *statusRecorder) Flush() {
	if f, ok := rec.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}


// writeHeader 截获状态码的写入，先记下再转发给真正的 w
func (rec *statusRecorder) WriteHeader(code int) {
	rec.status = code
	rec.ResponseWriter.WriteHeader(code)
}

// withLogging 是访问日志中间件，包装一个handler，记录每个请求的方法，路径，状态码和耗时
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

	// reply, err := arkChat(apiKey, snapshot)
	// if err != nil {
	// 	log.Printf("arkChat: %v", err)
	// 	http.Error(w, "model request failed", http.StatusBadGateway)
	// 	return
	// }
	flusher, ok := w.(http.Flusher)	// 类型断言，这层 w 支持即使推送吗
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	reply, err := arkChatStream(apiKey, snapshot, func(delta string) {
		fmt.Fprintf(w, "data: %q\n\n", delta)
		flusher.Flush()
	})
	if err != nil {
		log.Printf("arkChatStream: %v", err)
		fmt.Fprint(w, "data: [ERROR]\n\n")   // 以事件形式告知下游失败
		flusher.Flush()
		return                                // 不把残缺回复写进历史
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()

	historyMu.Lock()
	history = append(history, arkMessage{Role: "assistant", Content: reply})
	hj, mErr := json.Marshal(history)
	historyMu.Unlock()

	if mErr != nil {
		log.Printf("marshal history: %v", mErr)
	} else {
		log.Printf("chat: history: %s", hj)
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

// arkChatStream 发送流式对话请求，每收到一段增量文本调用 onDelta，
// 返回拼接后的完整恢复
func arkChatStream(apiKey string, messages []arkMessage, onDelta func(string)) (string, error) {
	var full strings.Builder

	err := postJSONStream(arkAPIURL, arkRequest{
		Model:		arkModelId,
		Messages:	messages,
		Stream:		true,
	}, map[string]string{
		"Authorization": "Bearer " + apiKey,
	}, func(line []byte) error {
		s := string(line)
		if !strings.HasPrefix(s, "data: ") {	// SSE 协议，有效行以 data: 开头
			return nil							// 空行，注释等忽略
		}
		s = strings.TrimPrefix(s, "data: ")
		if s == "[DONE]" {						// 结束标记
			return nil
		}

		var ev arkStreamEvent
		if err := json.Unmarshal([]byte(s), &ev); err != nil {
			return fmt.Errorf("decode stream event: %w", err)
		}
		if len(ev.Choices) == 0 {
			return nil
		}
		delta := ev.Choices[0].Delta.Content
		if delta == "" {
			return nil
		}
		full.WriteString(delta)					// 累计完整回复
		onDelta(delta)							// 增量交给调用方
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("ark stream: %w", err)
	}
	return full.String(), nil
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

// postJSONStream 发送 JSON POST 请求， 不等待完整响应，
// 将收到的每个数据块交给 onChunk 处理。
// 非 2xx 状态码视为错误。
func postJSONStream(url string, payload any, headers map[string]string, onChunk func([]byte) error) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("unexpected status %d: %s", resp.StatusCode, respBody)
	}

	scanner := bufio.NewScanner(resp.Body) // 按行读流
	for scanner.Scan() {
		if err := onChunk(scanner.Bytes()); err != nil {
			return fmt.Errorf("onChunk: %w", err)
		}
	}
	return scanner.Err()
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
