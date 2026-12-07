package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

// statusRecorder 包装 http.ResponseWriter，记录 handler 写入的状态码。
// handler 只能向 w 写，不能从 w 读，想事后知道状态码必须在写入时截获。
type statusRecorder struct {
	http.ResponseWriter // 内嵌，继承 ResponseWriter 的全部方法
	status              int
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

// newSessionID 生成 16 字符十六进制随机会话 id（trace id 复用同一生成器）
func newSessionID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// 加密随机源失败，使用纳秒时间戳保证唯一
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// validSessionID 校验传入的会话 id
func validSessionID(id string) bool {
	if len(id) != 16 {
		return false
	}

	_, err := strconv.ParseUint(id, 16, 64)
	return err == nil
}

// traceKey 是请求级 trace id 的 context 键
type contextKey string

const traceKey contextKey = "trace"

// traceFrom 从请求 context 中取 trace id；无则返回占位符
func traceFrom(ctx context.Context) string {
	if v, ok := ctx.Value(traceKey).(string); ok {
		return v
	}
	return "-"
}

// truncate 截断字符串用于日志摘要
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// withLogging 是访问日志中间件，包装一个 handler，
// 记录请求的方法、路径、状态码和耗时，并注入请求级 trace id
func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		// 生成请求级 trace id, 注入 context 供 handler 内所有日志携带
		trace := newSessionID()[:8]
		ctx := context.WithValue(r.Context(), traceKey, trace)
		r = r.WithContext(ctx)

		// 开始日志只记入口信息：status/duration 此时还没产生，放在结束日志里
		slog.Info("request started",
			"trace", trace,
			"method", r.Method,
			"path", r.URL.Path)
		next.ServeHTTP(rec, r.WithContext(ctx))
		slog.Info("request done",
			"trace", trace,
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start).String())
	})
}
