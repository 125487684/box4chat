package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/125487684/box4chat/chat"
	"github.com/125487684/box4chat/llm"
)

//go:embed web
var webFS embed.FS

var (
	chatHistory = &chat.History{}
	llmClient   *llm.Client
)

// chatRequest 是 /chat 接口的入参
type chatRequest struct {
	Message string `json:"message"`
}

// deltaEvent 是 /chat 下行 SSE 事件的负载
type deltaEvent struct {
	Delta string `json:"delta"`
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

// WriteHeader 截获状态码的写入，先记下再转发给真正的 w
func (rec *statusRecorder) WriteHeader(code int) {
	rec.status = code
	rec.ResponseWriter.WriteHeader(code)
}

// withLogging 是访问日志中间件，包装一个 handler，
// 记录请求的方法、路径、状态码和耗时
func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(rec, r) // 调用真正的 handler 并全程计时

		log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start))
	})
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

	snapshot := chatHistory.AddUser(req.Message)
	log.Printf("chat: received %q (history=%d)", req.Message, len(snapshot))

	flusher, ok := w.(http.Flusher) // 类型断言，这层 w 支持即时推送吗
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	reply, err := llmClient.ChatStream(r.Context(), snapshot, func(delta string) {
		if ev, err := json.Marshal(deltaEvent{Delta: delta}); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
		flusher.Flush()
	})
	if err != nil {
		log.Printf("ChatStream: %v", err)
		fmt.Fprint(w, "data: [ERROR]\n\n") // 以事件形式告知下游失败
		flusher.Flush()
		return // 不把残缺回复写进历史
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()

	chatHistory.AddAssistant(reply)
	log.Printf("chat: history: %s", chatHistory.JSON())
}

// loadLLMConfig 从环境变量读取模型服务配置并构造客户端。
// 默认值只是当前便利，换厂商时设置对应变量即可，无需改代码。
func loadLLMConfig() (*llm.Client, error) {
	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		return nil, errors.New("LLM_API_KEY not set")
	}
	baseURL := os.Getenv("LLM_BASE_URL")
	if baseURL == "" {
		baseURL = "https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions"
	}
	model := os.Getenv("LLM_MODEL")
	if model == "" {
		model = "ark-code-latest"
	}
	return llm.NewClient(baseURL, apiKey, model), nil
}

func main() {
	var err error
	if llmClient, err = loadLLMConfig(); err != nil {
		log.Fatal(err) // 配置不齐，启动即失败（fail fast 只适用于启动期）
	}

	webRoot, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", withLogging(http.FileServer(http.FS(webRoot))))
	mux.Handle("/chat", withLogging(http.HandlerFunc(chatHandler)))

	addr := ":8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); nil != err {
		log.Fatal(err)
	}
}
