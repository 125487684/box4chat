package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/125487684/box4chat/chat"
	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
	"github.com/125487684/box4chat/tools"
)

//go:embed web
var webFS embed.FS

var (
	llmMu        sync.Mutex
	chatSessions *chat.Sessions // main 中初始化
	llmClient    *llm.Client
	appStore     *store.Store
	toolRegistry *tools.Registry // main 中初始化
)

// chatRequest 是 /chat 接口的入参
type chatRequest struct {
	Message   string `json:"message"`
	SessionID string `json:"sessionId,omitempty"` // 不带则由服务端新建
}

// newSessionID 生成 16 字符十六进制随机会话 id
func newSessionID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// 加密随机源失败，使用纳秒时间戳保证唯一
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// deltaEvent 是 /chat 下行 SSE 事件的负载
type deltaEvent struct {
	Delta string `json:"delta"`
}

// statusEvent 是 /chat 下行的工具执行状态事件
type statusEvent struct {
	Status string `json:"status"`
}

// statusRecorder 包装 http.ResponseWriter，记录 handler 写入的状态码。
// handler 只能向 w 写，不能从 w 读，想事后知道状态码必须在写入时截获。
type statusRecorder struct {
	http.ResponseWriter // 内嵌，继承 ResponseWriter 的全部方法
	status              int
}

// configRequest 是 /config 接口入参
type configRequest struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
	Model   string `json:"model"`
}

// configResponse 是 /config 接口出参，不返回 apiKey
type configResponse struct {
	BaseURL string `json:"baseURL"`
	Model   string `json:"model"`
	HasKey  bool   `json:"hasKey"`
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

	// 请求不带 id， 新建
	id := req.SessionID
	if id == "" {
		id = newSessionID()
	}
	hist := chatSessions.Get(id)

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
		log.Printf("chat[%s]: save user msg: %v", id, err) // 保存失败时只打印日志
	}
	log.Printf("chat[%s]: received %q (history=%d)", id, req.Message, len(snapshot))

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
			log.Printf("chat[%s]: tool call: %s(%s)", id, call.Name, call.Arguments)
			result, err := toolRegistry.Execute(call)
			log.Printf("chat[%s]: tool result: %s (err=%v)", id, result, err)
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
		log.Printf("ChatStream: %v", err)
		fmt.Fprint(w, "data: [ERROR]\n\n") // 以事件形式告知下游失败
		flusher.Flush()
		return // 不把残缺回复写进历史
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()

	hist.AddAssistant(reply)
	if err := chatSessions.SaveMessage(id, llm.Message{Role: "assistant", Content: reply}); err != nil {
		log.Printf("chat[%s]: save assistant msg: %v", id, err)
	}
	log.Printf("chat[%s]: history: %s", id, hist.JSON())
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
		BaseURL: c.BaseURL(),
		Model:   c.Model(),
		HasKey:  c.HasKey(),
	})
}

// clientSnapshot 在锁内读取当前客户端引用
func clientSnapshot() *llm.Client {
	llmMu.Lock()
	defer llmMu.Unlock()
	return llmClient
}

// respondVerifyError 把探测错误按类别呈现：完整详情只进日志，
// 对外仅给粗粒度文案。上游 4xx 属配置问题（400），其余属环境问题（5xx）。
func respondVerifyError(w http.ResponseWriter, err error) {
	log.Printf("config: verify: %v", err)

	var ve *llm.VerifyError
	if !errors.As(err, &ve) {
		http.Error(w, "verify failed", http.StatusInternalServerError)
		return
	}
	switch ve.Kind {
	case llm.KindUpstream:
		if ve.Status >= 400 && ve.Status < 500 {
			http.Error(w, "upstream rejected config: check baseURL, key and model", http.StatusBadRequest)
		} else {
			http.Error(w, "upstream server error, try again later", http.StatusBadGateway)
		}
	case llm.KindNetwork:
		http.Error(w, "cannot reach upstream, try again later", http.StatusServiceUnavailable)
	case llm.KindMalformed:
		http.Error(w, "baseURL is not an OpenAI compatible chat endpoint", http.StatusBadRequest)
	}
}

// buildCandidate 基于基线客户端校验请求并构造候选客户端。
// apiKey 留空时，baseURL 相对基线未变且基线有 key 则沿用，否则拒绝
// （避免伪造请求把存量 key 投递到任意地址）。
func buildCandidate(req configRequest, base *llm.Client) (*llm.Client, error) {
	if req.BaseURL == "" || req.Model == "" {
		return nil, errors.New("baseURL and model are required")
	}
	apiKey := req.APIKey
	if apiKey == "" {
		if base == nil || !base.HasKey() {
			return nil, errors.New("apiKey is required")
		}
		normalize := func(u string) string { return strings.TrimSuffix(u, "/") }
		if normalize(req.BaseURL) != normalize(base.BaseURL()) {
			return nil, errors.New("apiKey is required when baseURL changes")
		}
		apiKey = base.APIKey()
	}
	return llm.NewClient(req.BaseURL, apiKey, req.Model), nil
}

// verifyHandler 用表单值构造候选客户端并探测连通性，不替换状态
// 与保存共用一套校验，保证二者接口一致
func verifyHandler(w http.ResponseWriter, r *http.Request) {
	var req configRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	candidate, err := buildCandidate(req, clientSnapshot())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := candidate.Verify(r.Context()); err != nil {
		respondVerifyError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// sessionsHandler 返回全部会话列表
func sessionsHandler(w http.ResponseWriter, r *http.Request) {
	list, err := appStore.ListSessions()
	if err != nil {
		log.Printf("sessions: list: %v", err)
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
		log.Printf("sessions: load %s: %v", id, err)
		http.Error(w, "load messages failed", http.StatusInternalServerError)
		return
	}
	if msgs == nil {
		msgs = []llm.Message{}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(msgs)
}

// setConfigHandler 接收浏览器提交的配置并且热替换 客户端
// 在途请求旧客户端跑，新请求使用新客户端
func setConfigHandler(w http.ResponseWriter, r *http.Request) {
	var req configRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	base := clientSnapshot()
	candidate, err := buildCandidate(req, base)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// 保存前先探测，验证不过的配置不保存生效
	if err := candidate.Verify(r.Context()); err != nil {
		respondVerifyError(w, err)
		return
	}

	llmMu.Lock()
	if llmClient != base { // 探测期间基线被并发请求替换过，拒绝覆盖（CAS）
		llmMu.Unlock()
		http.Error(w, "config changed concurrently, please retry", http.StatusConflict)
		return
	}
	llmClient = candidate
	llmMu.Unlock()

	if err := appStore.SetConfig("baseURL", req.BaseURL); err != nil {
		log.Printf("config: save baseURL: %v", err)
	}
	if err := appStore.SetConfig("model", req.Model); err != nil {
		log.Printf("config: save model: %v", err)
	}

	log.Printf("config: llm client replaced (model=%s baseURL=%s)", req.Model, req.BaseURL)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// loadLLMConfig 从环境变量读取模型服务配置并构造客户端。
// 默认值只是当前便利，换厂商时设置对应变量即可，无需改代码。
func loadLLMConfig(st *store.Store) (*llm.Client, error) {
	apiKey := os.Getenv("LLM_API_KEY")
	baseURL := os.Getenv("LLM_BASE_URL")
	model := os.Getenv("LLM_MODEL")

	// 环境变量 > 库中保存的配置 > 默认值
	if st != nil {
		if baseURL == "" {
			baseURL, _ = st.Config("baseURL")
		}
		if model == "" {
			model, _ = st.Config("model")
		}
	}
	if baseURL == "" {
		baseURL = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	if apiKey == "" {
		return nil, errors.New("LLM_API_KEY not set")
	}
	if model == "" {
		model = "ark-code-latest"
	}
	return llm.NewClient(baseURL, apiKey, model), nil
}

func main() {

	// 数据目录： 默认跟随系统约定（Windows：%APPDATA%\box4chat）,可使用 -data 指定新目录
	defaultDir, _ := os.UserConfigDir()
	dataDir := flag.String("data", filepath.Join(defaultDir, "box4chat"), "数据目录")
	flag.Parse()
	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatal(err)
	}

	st, err := store.Open(filepath.Join(*dataDir, "box4chat.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	appStore = st

	if llmClient, err = loadLLMConfig(st); err != nil {
		log.Printf("startup: %v", err)
		llmClient = nil
	}

	chatSessions = chat.NewSessions(st)

	toolRegistry = tools.NewRegistry()
	toolRegistry.Register(tools.Dice{})
	toolRegistry.Register(tools.TimeNow{})

	webRoot, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", withLogging(http.FileServer(http.FS(webRoot))))
	mux.Handle("/chat", withLogging(http.HandlerFunc(chatHandler)))
	mux.Handle("GET /config", withLogging(http.HandlerFunc(configHandler)))
	mux.Handle("POST /config", withLogging(http.HandlerFunc(setConfigHandler)))
	mux.Handle("POST /config/verify", withLogging(http.HandlerFunc(verifyHandler)))
	mux.Handle("GET /sessions", withLogging(http.HandlerFunc(sessionsHandler)))
	mux.Handle("GET /sessions/{id}", withLogging(http.HandlerFunc(sessionMessagesHandler)))

	addr := "127.0.0.1:8080"
	log.Printf("HTTP server listening on %s", addr)
	srv := &http.Server{Addr: addr, Handler: mux}

	// Ctrl+C / SIGTERM → context 取消（信号不再走默认的"立即终止"）
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// 监听放到 goroutine 里，主流程等待信号
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done() // 阻塞，直到收到关闭信号
	log.Printf("shutting down")

	// 给在途请求最多 10 秒收尾（流式回复可能还要写一会儿）
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	// main 返回 → defer st.Close() 执行 → 数据库正常关闭
}
