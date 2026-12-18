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

// fetchSource mengunduh & mengekstrak source repositori ke folder sementara.
// Symlink/hardlink dilewati dan path dibersihkan agar tidak bisa keluar dari folder tujuan.
func (v *Validator) fetchSource(ctx context.Context, r analyzer.RepoInfo) (string, int, error) {
	u, headers, err := v.archiveURL(r)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", 0, err
	}
	for k, val := range headers {
		req.Header.Set(k, val)
	}
	// Retry untuk gangguan jaringan sesaat (DNS, koneksi terputus, 5xx).
	var resp *http.Response
	for attempt := 1; ; attempt++ {
		resp, err = v.http.Do(req)
		if err == nil && resp.StatusCode < 500 {
			break
		}
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if attempt == 3 || ctx.Err() != nil {
			return "", 0, fmt.Errorf("gagal mengunduh source (setelah %d percobaan): %w", attempt, err)
		}
		select {
		case <-time.After(time.Duration(attempt*2) * time.Second):
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("gagal mengunduh source: HTTP %d", resp.StatusCode)
	}

	dir, err := os.MkdirTemp("", "rc-src-*")
	if err != nil {
		return "", 0, err
	}
	n, err := extractTarGz(io.LimitReader(resp.Body, v.cfg.MaxArchiveBytes+1), dir, v.cfg.MaxArchiveBytes)
	if err != nil {
		os.RemoveAll(dir)
		return "", 0, err
	}
	return dir, n, nil
}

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
