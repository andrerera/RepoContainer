package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const okBody = `{"choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"total_tokens":3}}`

func provider(url string) Provider {
	return Provider{ID: "t", Label: "AI", BaseURL: url, APIKey: "k", Model: "m"}
}

// Setiap panggilan membuka koneksi baru: koneksi lama yang mati tidak pernah dipakai ulang.
func TestChatJSONUsesFreshConnection(t *testing.T) {
	var conns int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, okBody)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			atomic.AddInt32(&conns, 1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := NewClient()
	for i := 0; i < 3; i++ {
		if _, _, err := c.ChatJSON(context.Background(), provider(srv.URL), []Message{{Role: "user", Content: "hi"}}, 10); err != nil {
			t.Fatal(err)
		}
	}
	if n := atomic.LoadInt32(&conns); n != 3 {
		t.Fatalf("koneksi baru = %d, mau 3 (satu per panggilan)", n)
	}
}

// Koneksi diputus sebelum ada balasan: diulang sekali dan berhasil.
func TestChatJSONRetriesEarlyConnectionReset(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		io.WriteString(w, okBody)
	}))
	defer srv.Close()
	out, _, err := NewClient().ChatJSON(context.Background(), provider(srv.URL), []Message{{Role: "user", Content: "hi"}}, 10)
	if err != nil || out != `{"ok":true}` {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("calls = %d, mau 2", n)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestRetryableConnErr(t *testing.T) {
	reset := &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	cases := []struct {
		err     error
		elapsed time.Duration
		want    bool
	}{
		{reset, time.Second, true},
		{&net.OpError{Op: "dial", Err: errors.New("no such host")}, time.Second, true},
		{reset, 30 * time.Second, false}, // AI mungkin sudah memproses
		{timeoutErr{}, time.Second, false},
		{context.DeadlineExceeded, time.Second, false},
		{context.Canceled, time.Second, false},
		{nil, time.Second, false},
	}
	for _, c := range cases {
		if got := retryableConnErr(c.err, c.elapsed); got != c.want {
			t.Errorf("retryableConnErr(%v, %s) = %v, mau %v", c.err, c.elapsed, got, c.want)
		}
	}
}
