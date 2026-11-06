package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

func fetch(url string) {
	// 带超时的 客户端(默认客户端没有超时)
	client := &http.Client{Timeout: 10 * time.Second}

	resp, err := client.Get(url)
	if err != nil {
		log.Printf("请求失败： %v", err)
		return
	}
	defer resp.Body.Close() // 必须关闭， 否则连接泄露

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Printf("读取响应失败： %v", err)
		return
	}
	log.Printf("状态码： %d\n响应： %s", resp.StatusCode, body)
}

func helloHandler(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "Hello, World!")
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", helloHandler)

	fetch("https://api.github.com/zen")

	addr := ":8080"
	log.Printf("HTTP server listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatal(err)
	}
}
