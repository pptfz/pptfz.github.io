package main

import (
	"errors"
	"io"
	"testing"
	"time"
)

// hangBody 模拟代理挂死：Read 永久阻塞，直到 Close 被调用
type hangBody struct{ closed chan struct{} }

func (b *hangBody) Read(p []byte) (int, error) {
	<-b.closed
	return 0, errors.New("read on closed body")
}
func (b *hangBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

// 验证：stall 超时后 watchdog 能真正中断阻塞中的 Read（旧版只打标记不中断，会永久卡死）
func TestStallWatchdogInterruptsBlockedRead(t *testing.T) {
	body := &hangBody{closed: make(chan struct{})}
	w := newStallWatchdog(body, 200*time.Millisecond)
	start := time.Now()
	_, err := io.Copy(io.Discard, w)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("期望 Read 被中断返回错误，实际无错误")
	}
	if !w.stalled() {
		t.Fatal("期望 stalled() = true")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("中断耗时 %v 过长，watchdog 未及时生效", elapsed)
	}
	t.Logf("阻塞 Read 在 %v 后被中断，错误：%v", elapsed, err)
}

// 验证：正常有数据流时 watchdog 不会误触发
func TestStallWatchdogNormalFlow(t *testing.T) {
	body := io.NopCloser(&slowReader{remaining: 5})
	w := newStallWatchdog(body, 300*time.Millisecond)
	n, err := io.Copy(io.Discard, w)
	if err != nil {
		t.Fatalf("正常读取被误中断：%v", err)
	}
	if n != 5 {
		t.Fatalf("读取字节数 %d，期望 5", n)
	}
	if w.stalled() {
		t.Fatal("正常读取不应标记 stalled")
	}
}

// slowReader 每次 Read 返回 1 字节，间隔 50ms（总耗时 250ms < stall 阈值内每次都有新数据）
type slowReader struct{ remaining int }

func (r *slowReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	time.Sleep(50 * time.Millisecond)
	p[0] = 'x'
	r.remaining--
	return 1, nil
}

func TestHumanSize(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{512, "512B"},
		{2048, "2.0KB"},
		{13576990, "12.9MB"},
		{1073741824, "1.0GB"},
	}
	for _, c := range cases {
		if got := humanSize(c.n); got != c.want {
			t.Errorf("humanSize(%d)=%s，期望 %s", c.n, got, c.want)
		}
	}
}
