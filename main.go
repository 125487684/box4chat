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
	"strings"
	"sync"
	"time"

	"github.com/125487684/box4chat/chat"
	"github.com/125487684/box4chat/llm"
)

//go:embed web
var webFS embed.FS

var (
	llmMu		sync.Mutex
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

// configRequest 是 /config 接口入参
type configRequest struct {
	BaseURL	string	`json:"baseURL"`
	APIKey	string	`json:"apiKey"`
	Model	string	`json:"model"`
}

// configResponse 是 /config 接口出参，不返回 apiKey
type configResponse struct {
	BaseURL	string	`json:"baseURL"`
	Model	string	`json:"model"`
	HasKey	bool	`json:"hasKey"`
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

	// 取引用加锁读：客户端可能被 /config 热替换，nil 表示尚未配置
	llmMu.Lock()
	client := llmClient
	llmMu.Unlock()
	if client == nil {
		http.Error(w, "llm client not configured", http.StatusServiceUnavailable)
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

	reply, err := client.ChatStream(r.Context(), snapshot, func(delta string) {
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

// configHandler 返回当前模型服务配置
func configHandler(w http.ResponseWriter, r *http.Request) {
	llmMu.Lock()
	c := llmClient
	llmMu.Unlock()

	if c == nil {
		http.Error(w, "llm client not configured", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(configResponse{
		BaseURL:	c.BaseURL(),
		Model:		c.Model(),
		HasKey:		c.HasKey(),
	})
}

// setConfigHandler 接收浏览器提交的配置并且热替换 客户端
// 在途请求旧客户端跑，新请求使用新客户端
func setConfigHandler(w http.ResponseWriter, r *http.Request) {
	var req configRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.BaseURL == "" || req.Model == "" {
		http.Error(w, "baseURL and model are required", http.StatusBadRequest)
		return
	}

	// apiKey 留空表示沿用当前已设置的密钥（换 model/baseURL 不必重输 key）
	// 修改 url 必须修改 apiKey 否则可以伪造配置请求获取 apiKey
	apiKey := req.APIKey
	if apiKey == "" {
		llmMu.Lock()
		c := llmClient
		llmMu.Unlock()
		if c == nil || !c.HasKey() {
			http.Error(w, "apiKey is required", http.StatusBadRequest)
			return
		}
		normalize := func(u string) string { return strings.TrimSuffix(u, "/") }
		if normalize(req.BaseURL) != normalize(c.BaseURL()) {
			http.Error(w, "apiKey is required when baseURL changes", http.StatusBadRequest)
			return
		}
		apiKey = c.APIKey()
	}

	newClient := llm.NewClient(req.BaseURL, apiKey, req.Model)

	llmMu.Lock()
	llmClient = newClient
	llmMu.Unlock()

	log.Printf("config: llm client replaced (model=%s baseURL=%s)", req.Model, req.BaseURL)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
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
		baseURL = "https://ark.cn-beijing.volces.com/api/coding/v3"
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
		// 环境变量缺失不阻断启动：允许纯靠页面配置（热替换路径）
		log.Printf("startup: %v (可在页面“模型设置”中配置)", err)
		llmClient = nil
	}

	webRoot, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", withLogging(http.FileServer(http.FS(webRoot))))
	mux.Handle("/chat", withLogging(http.HandlerFunc(chatHandler)))
	mux.Handle("GET /config", withLogging(http.HandlerFunc(configHandler)))
	mux.Handle("POST /config", withLogging(http.HandlerFunc(setConfigHandler)))

	addr := "127.0.0.1:8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); nil != err {
		log.Fatal(err)
	}
}
