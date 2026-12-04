package main

import (
	"context"
	"testing"
	"time"
)

// TestConfirmResolve 用户决定经 channel 投递到等待方
func TestConfirmResolve(t *testing.T) {
	r := newConfirmRegistry()
	id, ch := r.newConfirm()

	go r.resolve(id, true)
	select {
	case approved := <-ch:
		if !approved {
			t.Error("want approved=true")
		}
	case <-time.After(time.Second):
		t.Fatal("no result delivered")
	}
}

// TestConfirmResolveTwice 解析过的 id 再次解析是无害 no-op（防伪造重放）
func TestConfirmResolveTwice(t *testing.T) {
	r := newConfirmRegistry()
	id, ch := r.newConfirm()
	r.resolve(id, true)
	<-ch                // 先取走第一次投递（channel 有缓冲，不清空会误读遗留值）
	r.resolve(id, true) // 第二次：id 已删除，no-op
	select {
	case <-ch:
		t.Error("second resolve should not deliver")
	default:
	}
}

// TestConfirmUnknownID 不存在的 id 解析返回 false
func TestConfirmUnknownID(t *testing.T) {
	r := newConfirmRegistry()
	if r.resolve("no-such-id", true) {
		t.Error("unknown id should return false")
	}
}

// TestConfirmTimeout 超时视为拒绝，且清理待确认记录
func TestConfirmTimeout(t *testing.T) {
	r := newConfirmRegistry()
	id, ch := r.newConfirm()

	approved, reason := r.wait(context.Background(), id, ch, 50*time.Millisecond)
	if approved || reason == "" {
		t.Errorf("approved=%v reason=%q, want denial with reason", approved, reason)
	}
	if r.resolve(id, true) {
		t.Error("timed-out id should be cleaned up")
	}
}

// TestConfirmClientGone 客户端断开（ctx 取消）视为拒绝
func TestConfirmClientGone(t *testing.T) {
	r := newConfirmRegistry()
	id, ch := r.newConfirm()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消
	approved, reason := r.wait(ctx, id, ch, time.Minute)
	if approved || reason == "" {
		t.Errorf("approved=%v reason=%q, want denial", approved, reason)
	}
}
