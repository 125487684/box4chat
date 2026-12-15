package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"github.com/125487684/box4chat/chat"
	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
	"github.com/125487684/box4chat/tools"
)

//go:embed web
var webFS embed.FS

// 可调部署配置：集中声明；后续如需配置文件/flag，迁移入口在此
const (
	defaultAddr = "127.0.0.1:8080" // 监听地址（单用户本地，固定回环）
)

// 全局状态声明点：初始化在 main()，各文件按需使用
var (
	llmMu        sync.Mutex
	chatSessions *chat.Sessions // main 中初始化
	llmClient    *llm.Client
	appStore     *store.Store
	toolRegistry *tools.Registry        // main 中初始化
	filesRoot    string                 // 模型工作区根目录，main 中初始化
	confirms     = newConfirmRegistry() // 工具执行的用户确认注册表
)

func main() {

	// 数据目录： 默认跟随系统约定（Windows：%APPDATA%\box4chat）,可使用 -data 指定新目录
	defaultDir, _ := os.UserConfigDir()
	dataDir := flag.String("data", filepath.Join(defaultDir, "box4chat"), "数据目录")
	flag.Parse()
	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatal(err)
	}

	// 日志写入终端+文件两个目的地，LOG_LEVEL 控制级别（默认 info）
	logDir := filepath.Join(*dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		log.Fatal(err)
	}
	logFile, err := os.OpenFile(
		filepath.Join(logDir, "app-"+time.Now().Format("20060102-150405")+".log"),
		os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	defer logFile.Close()

	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(os.Stdout, logFile),
		&slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger) // 所有包的 slog 调用统一走此配置

	st, err := store.Open(filepath.Join(*dataDir, "box4chat.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	appStore = st

	if llmClient, err = loadLLMConfig(st); err != nil {
		slog.Warn("startup config incomplete", "err", err)
		llmClient = nil
	}

	chatSessions = chat.NewSessions(st)

	// 模型工作区：按会话切分子目录
	filesRoot = filepath.Join(*dataDir, "files")
	if err := os.MkdirAll(filesRoot, 0o755); err != nil {
		log.Fatal(err)
	}

	// 工具注册
	toolRegistry = tools.NewRegistry()
	toolRegistry.Register(tools.Dice{})
	toolRegistry.Register(tools.TimeNow{})
	toolRegistry.Register(tools.Note{})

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
	mux.Handle("POST /tool/confirm", withLogging(http.HandlerFunc(confirmHandler)))

	addr := defaultAddr
	slog.Info("server listening", "addr", addr)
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
	slog.Info("shutting down")

	// 给在途请求最多 10 秒收尾（流式回复可能还要写一会儿）
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "err", err)
	}
	// main 返回 → defer st.Close() 执行 → 数据库正常关闭
}
