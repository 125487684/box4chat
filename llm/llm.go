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
// 多轮对话是 user/assistant 交替的列表；工具调用追加 assistant(tool_calls)
// 与 tool(结果) 两种形态。
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // assistant：模型请求的工具调用
	ToolCallID string     `json:"tool_call_id,omitempty"` // tool：本结果对应的调用 id
}

// Tool 是发送给模型的工具声明
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  string `json:"parameters"` // 参数 JSON schema 原始串，协议层不解析
}

// ToolCall 一次工具调用，由流式碎片按 index 聚合而成
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // 原始参数 JSON 串，由执行方解析
}

// MarshalJSON 输出协议要求的形状：
// {"id":"...","type":"function","function":{"name":"...","arguments":"..."}}
// 入站解析（流式碎片）和出站编组（回喂消息）使用同一类型，形状以此方法对齐协议。
func (tc ToolCall) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}{
		ID:   tc.ID,
		Type: "function",
		Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{Name: tc.Name, Arguments: tc.Arguments},
	})
}

// request 对应 chat/completions 的请求体
type request struct {
	Model     string         `json:"model"`
	Messages  []Message      `json:"messages"`
	Stream    bool           `json:"stream,omitempty"`     // omitempty: false 时不出现在 JSON 中
	MaxTokens int            `json:"max_tokens,omitempty"` // omitempty：0 时不出现在 JSON 中
	Tools     []protocolTool `json:"tools,omitempty"`
}

// protocolTool 是协议格式的工具声明（type + function 包裹）
type protocolTool struct {
	Type     string   `json:"type"`
	Function toolFunc `json:"function"`
}

type toolFunc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"` // 原样转发，合法性由工具定义方保证
}

// toProtocolTools 将内部 Tool 列表转换为协议格式
func toProtocolTools(tools []Tool) []protocolTool {
	out := make([]protocolTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, protocolTool{
			Type:     "function",
			Function: toolFunc{Name: t.Name, Description: t.Description, Parameters: json.RawMessage(t.Parameters)},
		})
	}
	return out
}

// streamEvent 对应流式响应中单个事件的负载
type streamEvent struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

// streamResult 是一次流式请求的聚合结果
type streamResult struct {
	Text      string     // 全部文本增量
	ToolCalls []ToolCall // 按 index 顺序聚合的工具调用
	Finish    string     // finish_reason：stop=正常结束，tool_calls=要求调工具
}

// streamOnce 发送一次流式请求，聚合文本和工具调用碎片。
// 文本增量实时交给 onDelta，工具调用碎片按 index 聚合。
func (c *Client) streamOnce(ctx context.Context, req request, onDelta func(string)) (*streamResult, error) {
	var text strings.Builder
	pending := map[int]*ToolCall{} // index → 聚合中的调用
	var order []int                // index 出现的顺序，保证结果有序
	finish := ""

	err := c.postJSONStream(ctx, req, func(line []byte) error {
		s := string(line)
		if !strings.HasPrefix(s, "data: ") {
			return nil
		}
		s = strings.TrimPrefix(s, "data: ")
		if s == "[DONE]" {
			return nil
		}

		var ev streamEvent
		if err := json.Unmarshal([]byte(s), &ev); err != nil {
			return fmt.Errorf("decode stream event: %w", err)
		}
		if len(ev.Choices) == 0 {
			return nil
		}
		choice := ev.Choices[0]
		if choice.FinishReason != "" {
			finish = choice.FinishReason
		}
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			onDelta(choice.Delta.Content)
		}
		for _, tc := range choice.Delta.ToolCalls {
			p, ok := pending[tc.Index]
			if !ok {
				p = &ToolCall{}
				pending[tc.Index] = p
				order = append(order, tc.Index)
			}
			if tc.ID != "" {
				p.ID = tc.ID
			}
			if tc.Function.Name != "" {
				p.Name = tc.Function.Name
			}
			p.Arguments += tc.Function.Arguments // 碎片拼接——arguments 分多片到达
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	res := &streamResult{Text: text.String(), Finish: finish}
	for _, idx := range order {
		res.ToolCalls = append(res.ToolCalls, *pending[idx])
	}
	return res, nil
}

// endpoint 返回完整的对话端点：baseURL 指到版本前缀（如 /v1），
// 客户端按 OpenAI 兼容协议补全 /chat/completions
func (c *Client) endpoint() string {
	return strings.TrimSuffix(c.baseURL, "/") + "/chat/completions"
}

// ChatStream 发送流式对话请求（无工具），每收到一段增量文本调用 onDelta，
// 返回拼接后的完整回复。
func (c *Client) ChatStream(ctx context.Context, messages []Message, onDelta func(string)) (string, error) {
	res, err := c.streamOnce(ctx, request{
		Model:    c.model,
		Messages: messages,
		Stream:   true,
	}, onDelta)
	if err != nil {
		return "", fmt.Errorf("llm stream: %w", err)
	}
	return res.Text, nil
}

// ChatWithTools 带工具的对话循环：模型可请求调用工具，执行结果回喂后继续，
// 直到模型产出文本回答。maxRounds 防止模型无限要求调工具。
// onDelta 接收文本增量，onStatus 接收状态时间
func (c *Client) ChatWithTools(ctx context.Context, msgs []Message, systemPrompt string,
	tools []Tool, exec func(ToolCall) (string, error), onDelta func(string),
	onStatus func(string)) (string, error) {

	const maxRounds = 3
	conv := make([]Message, 0, len(msgs)+5)
	conv = append(conv, Message{Role: "system", Content: systemPrompt})
	conv = append(conv, msgs...)

	for round := 0; round < maxRounds; round++ {
		res, err := c.streamOnce(ctx, request{
			Model:    c.model,
			Messages: conv,
			Tools:    toProtocolTools(tools),
			Stream:   true,
		}, onDelta)
		if err != nil {
			return "", fmt.Errorf("llm stream: %w", err)
		}

		if res.Finish != "tool_calls" {
			return res.Text, nil // 正常文本结束
		}

		// 协议要求：assistant(tool_calls) 先于 tool(结果) 入列
		conv = append(conv, Message{Role: "assistant", ToolCalls: res.ToolCalls})
		for _, call := range res.ToolCalls {
			onStatus("正在调用 " + call.Name + "...")
			result, err := exec(call)
			if err != nil {
				// 执行失败不中断循环：把错误作为结果回喂，让模型自行处置
				result = fmt.Sprintf(`{"error": %q}`, err.Error())
			}
			conv = append(conv, Message{
				Role:       "tool",
				Content:    result,
				ToolCallID: call.ID,
			})
		}
		onStatus("调用完成，正在思考...")
	}
	return "", fmt.Errorf("tool call loop exceeded %d rounds", maxRounds)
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
