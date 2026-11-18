package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Client 是 OpenAI 兼容对话服务的客户端。
// baseURL/model 由调用方注入，客户端不绑定任何厂商。
type Client struct {
	baseURL       string
	apiKey        string
	model         string
	http          *http.Client
	verifyTimeout time.Duration // verify 的探测超时
}

// NewClient 创建对话客户端，baseURL 指到 OpenAI 兼容服务的版本前缀
// （如 https://host/v1），端点后缀由客户端补全。
func NewClient(baseURL, apiKey, model string) *Client {
	return &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		model:   model,
		http: &http.Client{
			// 不设整体 Timeout：流式响应的 body 读取可能持续数分钟，
			// 各阶段的限时交给 Transport
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext, // TCP 建连 10s
				TLSHandshakeTimeout:   10 * time.Second,                                     // TLS 握手 10s
				ResponseHeaderTimeout: 30 * time.Second,                                     // 等响应头 30s（上游收到请求后必须在 30s 内开始回话）
				IdleConnTimeout:       90 * time.Second,                                     // 空闲连接池回收
			},
		},
		verifyTimeout: 10 * time.Second,
	}
}

// Message 是聊天消息的最小单元，Role 为 user/assistant。
// 多轮对话就是这二者交替的列表。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// request 对应 chat/completions 的请求体
type request struct {
	Model     string    `json:"model"`
	Messages  []Message `json:"messages"`
	Stream    bool      `json:"stream,omitempty"`     // omitempty: false 时不出现在 JSON 中
	MaxTokens int       `json:"max_tokens,omitempty"` // omitempty：0 时不出现在 JSON 中
}

// streamEvent 对应流式响应中单个事件的负载
type streamEvent struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
}

// ChatStream 发送流式对话请求，每收到一段增量文本调用 onDelta，
// 返回拼接后的完整回复。
func (c *Client) ChatStream(ctx context.Context, messages []Message, onDelta func(string)) (string, error) {
	var full strings.Builder

	err := c.postJSONStream(ctx, request{
		Model:    c.model,
		Messages: messages,
		Stream:   true,
	}, func(line []byte) error {
		s := string(line)
		if !strings.HasPrefix(s, "data: ") { // SSE 协议，有效行以 data: 开头
			return nil // 空行、注释等忽略
		}
		s = strings.TrimPrefix(s, "data: ")
		if s == "[DONE]" { // 结束标记
			return nil
		}

		var ev streamEvent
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
		full.WriteString(delta) // 累计完整回复
		onDelta(delta)          // 增量交给调用方
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("llm stream: %w", err)
	}
	return full.String(), nil
}

// endpoint 返回完整的对话端点：baseURL 指到版本前缀（如 /v1），
// 客户端按 OpenAI 兼容协议补全 /chat/completions
func (c *Client) endpoint() string {
	return strings.TrimSuffix(c.baseURL, "/") + "/chat/completions"
}

// postJSONStream 向 Client 的端点发送 JSON POST 请求，不等待完整响应，
// 将收到的每行数据交给 onChunk 处理。
// 非 2xx 状态码视为错误，错误信息包含响应内容。
func (c *Client) postJSONStream(ctx context.Context, payload any, onChunk func([]byte) error) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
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

// Kind 标识探测失败的原因类别
type Kind string

const (
	KindNetwork   Kind = "network"   // 连接失败：超时、DNS、TLS、拒绝连接
	KindUpstream  Kind = "upstream"  // 上游返回非 2xx
	KindMalformed Kind = "malformed" // 2xx 但响应不是合法对话响应
)

// VerifyError 是探测失败的结构化错误。Detail 携带上游原始信息，
// 仅供服务端日志，调用方不得将其拼进对外响应。
type VerifyError struct {
	Kind   Kind
	Status int // Kind == KindUpstream 时有效
	Detail string
}

// Error 返回包含完整详情的错误文本，用于日志
func (e *VerifyError) Error() string {
	switch e.Kind {
	case KindUpstream:
		return fmt.Sprintf("upstream status %d: %s", e.Status, e.Detail)
	case KindMalformed:
		return fmt.Sprintf("unexpected response: %s", e.Detail)
	default:
		return fmt.Sprintf("network: %s", e.Detail)
	}
}

// Verify 发送一个 max_tokens=1 的最小请求，验证端点连通性和凭证有效性。
// 带 10s 超时，只读不产生任何状态变更。
func (c *Client) Verify(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.verifyTimeout)
	defer cancel()

	body, err := json.Marshal(request{
		Model:     c.model,
		Messages:  []Message{{Role: "user", Content: "ping"}},
		MaxTokens: 1,
	})
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return &VerifyError{Kind: KindNetwork, Detail: err.Error()}
	}
	defer resp.Body.Close()

	// 2xx 也不能只看状态码：baseURL 指到任意返回 200 的服务器时会误判通过，
	// 必须确认响应体确实是 chat/completions 的结构（有 choices）
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &VerifyError{
			Kind:   KindUpstream,
			Status: resp.StatusCode,
			Detail: fmt.Sprintf("%.512s", respBody), // 详情截断，只进日志
		}
	}

	var probe struct {
		Choices []struct{} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &probe); err != nil || len(probe.Choices) == 0 {
		return &VerifyError{
			Kind:   KindMalformed,
			Detail: fmt.Sprintf("%.200s", respBody),
		}
	}
	return nil
}

// BaseURL 返回当前端点地址
func (c *Client) BaseURL() string { return c.baseURL }

// Model 返回当前模型标识
func (c *Client) Model() string { return c.model }

// HasKey 返回是否配置密钥
func (c *Client) HasKey() bool { return c.apiKey != "" }

// APIKey 返回当前密钥。仅供服务端内部构造新 Client 使用，
// 不得出现在任何对外响应中。
func (c *Client) APIKey() string { return c.apiKey }
