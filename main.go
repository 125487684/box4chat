package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

var client = &http.Client{Timeout: 10 * time.Second}

type demoPayload struct {
	Message string `json:"message"`
	From    string `json:"from"`
}

type echoResponse struct {
	JSON demoPayload `json:"json"`
}

// postJSON 以 JSON 编码 payload 并向 url 发送 POST 请求，返回响应体；
// 非 2xx 状态码视为错误，错误信息包含响应内容
func postJSON(url string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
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

	respBody, err := postJSON("http://httpbin.org/post", demoPayload{
		Message: "hello from box4chat",
		From:    "M1",
	})
	if err != nil {
		log.Printf("postJSON: %v", err)
	} else {
		var echo echoResponse
		if err := json.Unmarshal(respBody, &echo); err != nil {
			log.Printf("unmarshal: %v, raw: %s", err, respBody)
		} else {
			log.Printf("echo ok: %s (from %s)", echo.JSON.Message, echo.JSON.From)
		}
	}

	addr := ":8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); nil != err {
		log.Fatal(err)
	}
}
