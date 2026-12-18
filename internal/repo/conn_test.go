package repo

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Permintaan pertama menggantung (seperti koneksi yang mati diam-diam). Percobaan berikutnya
// harus selesai lewat koneksi baru, jauh sebelum batas waktu analisis.
func TestGetRetriesHungRequestOnFreshConnection(t *testing.T) {
	var calls int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	defer close(release)

	c := NewClient("", "", nil)
	c.AttemptTimeout = 300 * time.Millisecond
	before := c.httpClient()
	start := time.Now()
	resp, err := c.get(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("harus berhasil setelah percobaan ulang: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "ok") {
		t.Fatalf("body = %q", b)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("terlalu lama: %s", d)
	}
	if c.httpClient() == before {
		t.Fatal("koneksi harus diganti setelah percobaan yang menggantung")
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("calls = %d, mau 2", n)
	}
}

func TestGetAllAttemptsHangReportsHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := NewClient("", "", nil)
	c.AttemptTimeout = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := c.get(ctx, srv.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "tidak membalas dalam") {
		t.Fatalf("pesan error harus menyebut host yang tidak membalas: %v", err)
	}
}

// Body yang terputus di tengah juga mengganti koneksi.
func TestBodyReadErrorResetsConnections(t *testing.T) {
	c := NewClient("", "", nil)
	before := c.httpClient()
	b := &cancelBody{ReadCloser: io.NopCloser(errReader{}), cancel: func() {}, onErr: c.resetConnections}
	io.ReadAll(b)
	b.Close()
	if c.httpClient() == before {
		t.Fatal("koneksi harus diganti setelah body gagal dibaca")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, context.DeadlineExceeded }
