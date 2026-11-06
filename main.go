package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
	"net/http/httputil"
)

const (
	arkAPIURL = "https://ark.cn-beijing.volces.com/api/coding/v3/chat/completions"
	arkModelId = "ark-code-latest"
)

var client = &http.Client{Timeout: 10 * time.Second}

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
}

// arkResponse 对应方舟的响应体，只声明用到的字段，JSON中多余字段会被静默忽略
type arkResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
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
		return "", fmt.Errorf("decode ark response: %w", err, )
	}
	if len(resp.Choices) == 0 {
		// 完整响应放进错误，方便排查
		return "", fmt.Errorf("empty choices, raw response: %s", body)
	}
	return resp.Choices[0].Message.Content, nil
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

	// 在 postJSON 的 client.Do(req) 之前插入：
	dump, err := httputil.DumpRequestOut(req, true)  // true = 连 body 一起 dump
	if err != nil {
		log.Printf("dump: %v", err)
	} else {
		log.Printf("---- outgoing request ----\n%s\n--------------------------", dump)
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

func helloHandler(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "Hello, World")
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", helloHandler)

	apiKey := os.Getenv("ARK_API_KEY")
	if apiKey == "" {
		log.Fatal("ARK_API_KEY not set")
	}

	reply, err := arkChat(apiKey, []arkMessage{
		{Role: "user", Content: "用一句话介绍你自己"},
	})
	if err != nil {
		log.Fatalf("arkChat: %v", err)
	}
	log.Printf("model reply: %s", reply)

	addr := ":8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); nil != err {
		log.Fatal(err)
	}
}
