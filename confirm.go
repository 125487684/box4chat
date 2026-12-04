package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// confirmRegistry 管理待确认的执行请求：SSE 下发卡片，HTTP 回传决定。
// SSE 是单向的，用户决定通过独立的 POST /tool/confirm 回传。
type confirmRegistry struct {
	mu      sync.Mutex
	pending map[string]chan bool
}

func newConfirmRegistry() *confirmRegistry {
	return &confirmRegistry{pending: make(map[string]chan bool)}
}

// newConfirm 生成不可猜测的确认 id 和对应的等待通道
func (r *confirmRegistry) newConfirm() (string, chan bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// 随机源失败极罕见，纳秒时间戳兜底保证 id 唯一
		b = []byte(fmt.Sprintf("%x", time.Now().UnixNano()))
	}
	id := hex.EncodeToString(b)
	ch := make(chan bool, 1)
	r.pending[id] = ch
	return id, ch
}

// resolve 将用户的决定投递给等待方；id 不存在（过期/伪造）为无害 no-op。
// 返回值指示 id 是否真实存在（接口据此区分 200 与 404）。
func (r *confirmRegistry) resolve(id string, approved bool) bool {
	r.mu.Lock()
	ch, ok := r.pending[id]
	if ok {
		delete(r.pending, id) // 只取一次：重复解析/伪造重放无效
	}
	r.mu.Unlock()
	if ok {
		ch <- approved
	}
	return ok
}

// wait 阻塞等待用户决定。timeout <= 0 表示永久等待：
// 仅用户响应或客户端断开（ctx 取消）可结束。返回 (是否批准, 拒绝原因)。
func (r *confirmRegistry) wait(ctx context.Context, id string, ch chan bool,
	timeout time.Duration) (bool, string) {

	// 永久等待模式：没有超时分支
	if timeout <= 0 {
		select {
		case approved := <-ch:
			return approved, ""
		case <-ctx.Done():
			r.mu.Lock()
			delete(r.pending, id)
			r.mu.Unlock()
			return false, "client disconnected"
		}
	}

	// 限时模式
	select {
	case approved := <-ch:
		return approved, ""
	case <-time.After(timeout):
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
		return false, "confirmation timeout"
	case <-ctx.Done():
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
		return false, "client disconnected"
	}
}
