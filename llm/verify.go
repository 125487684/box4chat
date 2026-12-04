package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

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
