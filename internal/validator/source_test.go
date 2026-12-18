package validator

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sampleTarGz: arsip seperti codeload GitHub (folder teratas "owner-repo-sha/"). Isinya
// dibuat acak-ish dan cukup besar agar terkirim dalam beberapa potongan.
func sampleTarGz(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	tw := tar.NewWriter(gz)
	big := strings.Repeat("0123456789abcdef", 16<<10) // 256 KB
	for _, f := range []struct{ name, body string }{{"repo-abc/", ""}, {"repo-abc/main.go", "package main\n"}, {"repo-abc/data.txt", big}} {
		h := &tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(f.name, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		}
		tw.WriteHeader(h)
		tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func testValidator() *Validator {
	return &Validator{cfg: Config{MaxArchiveBytes: 50 << 20}, http: newSourceHTTP()}
}

func checkExtracted(t *testing.T, dir string, n int) {
	t.Helper()
	defer os.RemoveAll(dir)
	if n != 2 {
		t.Fatalf("jumlah file = %d, mau 2", n)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "main.go")); err != nil || string(b) != "package main\n" {
		t.Fatalf("main.go: %q %v", b, err)
	}
}

// Unduhan pertama berhenti mengirim data di tengah jalan (koneksi mati diam-diam).
func TestDownloadSourceRetriesStalledDownload(t *testing.T) {
	old := sourceStallTimeout
	sourceStallTimeout = 300 * time.Millisecond
	defer func() { sourceStallTimeout = old }()

	arc := sampleTarGz(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Write(arc[:len(arc)/3])
			w.(http.Flusher).Flush()
			<-r.Context().Done() // macet: tidak ada data lagi
			return
		}
		w.Write(arc)
	}))
	defer srv.Close()

	start := time.Now()
	dir, n, err := testValidator().downloadSource(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("harus berhasil setelah diulang: %v", err)
	}
	checkExtracted(t, dir, n)
	if c := atomic.LoadInt32(&calls); c != 2 {
		t.Fatalf("calls = %d, mau 2", c)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("terlalu lama: %s", d)
	}
}

// Koneksi diputus server di tengah unduhan.
func TestDownloadSourceRetriesCutConnection(t *testing.T) {
	arc := sampleTarGz(t)
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			conn, bufw, _ := w.(http.Hijacker).Hijack()
			bufw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(arc)) + "\r\n\r\n")
			bufw.Write(arc[:len(arc)/2])
			bufw.Flush()
			conn.Close()
			return
		}
		w.Write(arc)
	}))
	defer srv.Close()
	dir, n, err := testValidator().downloadSource(context.Background(), srv.URL, nil)
	if err != nil {
		t.Fatalf("harus berhasil setelah diulang: %v", err)
	}
	checkExtracted(t, dir, n)
}

// 404 dan arsip yang bukan gzip tidak diulang.
func TestDownloadSourceNoRetryForPermanentErrors(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"404":  func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"html": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>login</html>")) },
	} {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			h(w, r)
		}))
		_, _, err := testValidator().downloadSource(context.Background(), srv.URL, nil)
		srv.Close()
		if err == nil || atomic.LoadInt32(&calls) != 1 {
			t.Errorf("%s: err=%v calls=%d (mau error, 1 panggilan)", name, err, calls)
		}
	}
}
