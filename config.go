package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/125487684/box4chat/llm"
	"github.com/125487684/box4chat/store"
)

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
	var ve *llm.VerifyError
	if !errors.As(err, &ve) {
		slog.Error("verify failed (unexpected error type)", "err", err)
		http.Error(w, "verify failed", http.StatusInternalServerError)
		return
	}
	// 级别按类别：4xx 是用户可修的配置问题（Warn），其余是环境问题（Error）
	if ve.Kind == llm.KindUpstream && ve.Status >= 400 && ve.Status < 500 {
		slog.Warn("config verify rejected", "kind", string(ve.Kind), "status", ve.Status, "detail", ve.Detail)
	} else {
		slog.Error("config verify failed", "kind", string(ve.Kind), "status", ve.Status, "detail", ve.Detail)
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
		slog.Error("config save failed", "key", "baseURL", "err", err)
	}
	if err := appStore.SetConfig("model", req.Model); err != nil {
		slog.Error("config save failed", "key", "model", "err", err)
	}

	if req.APIKey != "" {
		if err := appStore.SetConfig("apiKey", req.APIKey); err != nil {
			slog.Error("config save failed", "key", "apiKey", "err", err)
		}
	}

	slog.Info("llm client replaced", "model", req.Model, "baseURL", req.BaseURL)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// loadLLMConfig 构造客户端，config 表 > 环境变量。
func loadLLMConfig(st *store.Store) (*llm.Client, error) {
	var baseURL, model string
	var apiKey string

	if st != nil {
		baseURL, _ = st.Config("baseURL")
		model, _ = st.Config("model")
		apiKey, _ = st.Config("apiKey")
	}
	if apiKey == "" {
		apiKey = os.Getenv("LLM_API_KEY")
	}
	if baseURL == "" {
		baseURL = os.Getenv("LLM_BASE_URL")
	}
	if model == "" {
		model = os.Getenv("LLM_MODEL")
	}
	if baseURL == "" {
		baseURL = "https://ark.cn-beijing.volces.com/api/coding/v3"
	}
	if apiKey == "" {
		return nil, errors.New("LLM_API_KEY not set (neither in database nor environment)")
	}
	if model == "" {
		model = "ark-code-latest"
	}
	return llm.NewClient(baseURL, apiKey, model), nil
}
