package validator

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"repocontainer/internal/analyzer"
)

// errTooLarge dikembalikan jika isi repositori melebihi batas ukuran.
var errTooLarge = errors.New("repositori terlalu besar untuk divalidasi")

// archiveURL mengembalikan URL tarball (.tar.gz) repositori pada branch tertentu.
func (v *Validator) archiveURL(r analyzer.RepoInfo) (string, map[string]string, error) {
	h := map[string]string{"User-Agent": "RepoContainer/1.0"}
	owner, name, ok := strings.Cut(r.FullName, "/")
	switch r.Provider {
	case "github":
		if !ok {
			return "", nil, errors.New("nama repositori tidak valid")
		}
		// codeload tidak memakai kuota REST API GitHub (60 request/jam tanpa token).
		return fmt.Sprintf("https://codeload.github.com/%s/%s/tar.gz/%s",
			url.PathEscape(owner), url.PathEscape(name), escapeRef(r.Branch)), h, nil
	case "gitlab":
		if v.cfg.GitLabToken != "" {
			h["PRIVATE-TOKEN"] = v.cfg.GitLabToken
		}
		return fmt.Sprintf("https://%s/api/v4/projects/%s/repository/archive.tar.gz?sha=%s",
			r.Host, url.PathEscape(r.FullName), url.QueryEscape(r.Branch)), h, nil
	}
	return "", nil, fmt.Errorf("provider %q tidak didukung", r.Provider)
}

// escapeRef meng-escape nama branch per segmen (branch boleh mengandung "/").
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// sourceStallTimeout: unduhan source dianggap macet jika tidak ada data masuk selama ini.
// Batas total (5 menit) saja tidak cukup: koneksi yang mati di tengah unduhan membuat
// validasi menunggu sampai batas itu habis, lalu gagal tanpa percobaan ulang.
var sourceStallTimeout = 45 * time.Second

// newSourceHTTP: klien unduhan source. Setiap unduhan membuka koneksi baru
// (DisableKeepAlives), jadi koneksi lama yang mati diam-diam tidak pernah dipakai ulang.
func newSourceHTTP() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	t.ResponseHeaderTimeout = 60 * time.Second
	return &http.Client{Transport: t, Timeout: 5 * time.Minute}
}

// fetchSource mengunduh & mengekstrak source repositori ke folder sementara.
// Symlink/hardlink dilewati dan path dibersihkan agar tidak bisa keluar dari folder tujuan.
func (v *Validator) fetchSource(ctx context.Context, r analyzer.RepoInfo) (string, int, error) {
	u, headers, err := v.archiveURL(r)
	if err != nil {
		return "", 0, err
	}
	return v.downloadSource(ctx, u, headers)
}

// downloadSource: unduh + ekstrak, diulang sampai 3 kali (koneksi baru) untuk gangguan
// jaringan: DNS/koneksi gagal, 5xx, atau unduhan yang macet/terputus di tengah jalan.
func (v *Validator) downloadSource(ctx context.Context, u string, headers map[string]string) (string, int, error) {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			select {
			case <-time.After(time.Duration((attempt-1)*2) * time.Second):
			case <-ctx.Done():
				return "", 0, ctx.Err()
			}
		}
		dir, n, err, retry := v.downloadOnce(ctx, u, headers)
		if err == nil {
			return dir, n, nil
		}
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		if !retry {
			return "", 0, err
		}
		lastErr = err
	}
	return "", 0, fmt.Errorf("gagal mengunduh source (setelah 3 percobaan): %w", lastErr)
}

func (v *Validator) downloadOnce(ctx context.Context, u string, headers map[string]string) (string, int, error, bool) {
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, u, nil)
	if err != nil {
		return "", 0, err, false
	}
	for k, val := range headers {
		req.Header.Set(k, val)
	}
	client := v.http
	if client == nil {
		client = newSourceHTTP()
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err, true
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode), true
	}
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("gagal mengunduh source: HTTP %d", resp.StatusCode), false
	}

	dir, err := os.MkdirTemp("", "rc-src-*")
	if err != nil {
		return "", 0, err, false
	}
	body := newStallReader(resp.Body, sourceStallTimeout, cancel)
	defer body.stop()
	n, err := extractTarGz(io.LimitReader(body, v.cfg.MaxArchiveBytes+1), dir, v.cfg.MaxArchiveBytes)
	if err != nil {
		os.RemoveAll(dir)
		switch {
		case body.stalled():
			return "", 0, fmt.Errorf("unduhan source macet: tidak ada data selama %s", sourceStallTimeout), true
		case errors.Is(err, errTooLarge), errors.Is(err, gzip.ErrHeader):
			return "", 0, err, false // ukuran/format: mengulang tidak mengubah hasil
		}
		return "", 0, err, true // terputus di tengah (EOF tak terduga, koneksi reset)
	}
	return dir, n, nil, false
}

// stallReader membatalkan unduhan jika tidak ada data masuk selama d.
type stallReader struct {
	r     io.Reader
	d     time.Duration
	t     *time.Timer
	fired atomic.Bool
}

func newStallReader(r io.Reader, d time.Duration, cancel context.CancelFunc) *stallReader {
	s := &stallReader{r: r, d: d}
	s.t = time.AfterFunc(d, func() {
		s.fired.Store(true)
		cancel()
	})
	return s
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.t.Reset(s.d)
	}
	return n, err
}

func (s *stallReader) stop()         { s.t.Stop() }
func (s *stallReader) stalled() bool { return s.fired.Load() }

func extractTarGz(r io.Reader, dest string, maxBytes int64) (int, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, fmt.Errorf("arsip tidak valid: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	files := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return files, fmt.Errorf("arsip rusak: %w", err)
		}
		// Buang folder teratas (mis. "owner-repo-sha/").
		name := strings.ReplaceAll(h.Name, "\\", "/")
		_, rest, ok := strings.Cut(name, "/")
		if !ok || rest == "" {
			continue
		}
		clean := path.Clean(rest)
		if clean == "." || strings.HasPrefix(clean, "../") || clean == ".." || path.IsAbs(clean) {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(clean))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return files, err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxBytes {
				return files, errTooLarge
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return files, err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755 // pertahankan bit executable (mvnw, gradlew, script)
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return files, err
			}
			_, err = io.Copy(f, io.LimitReader(tr, h.Size))
			f.Close()
			if err != nil {
				return files, err
			}
			files++
		default:
			// symlink, hardlink, device, dll. dilewati demi keamanan
		}
	}
	return files, nil
}
