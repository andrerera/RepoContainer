// Package repo mengambil metadata, struktur file, dan isi file dari repositori
// publik GitHub/GitLab memakai REST API mereka (tanpa perlu git clone).
package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry adalah satu item dalam pohon file repositori.
type Entry struct {
	Path string `json:"path"`
	Type string `json:"type"` // "blob" (file) atau "tree" (folder)
	Size int64  `json:"size"` // 0 jika tidak diketahui (GitLab tidak mengembalikan ukuran)
}

// Repo menyimpan informasi repositori yang sedang dianalisis.
type Repo struct {
	Provider    string  `json:"provider"` // github | gitlab
	Host        string  `json:"host"`
	Owner       string  `json:"owner"` // untuk GitLab: namespace lengkap (group/subgroup)
	Name        string  `json:"name"`
	Branch      string  `json:"branch"`
	WebURL      string  `json:"webUrl"`
	Description string  `json:"description"`
	Stars       int     `json:"stars"`
	Truncated   bool    `json:"truncated"`
	Entries     []Entry `json:"-"`

	projectID string // GitLab: id numerik proyek
}

// FullName mengembalikan "owner/name".
func (r *Repo) FullName() string { return r.Owner + "/" + r.Name }

// Client adalah klien HTTP untuk GitHub & GitLab.
type Client struct {
	HTTP        *http.Client
	GitHubToken string
	GitLabToken string
	// GitLabHosts adalah daftar host GitLab yang diizinkan (selain gitlab.com),
	// misalnya GitLab self-hosted milik kampus/kantor.
	GitLabHosts []string
	// AttemptTimeout: batas waktu satu percobaan GET. Tiga percobaan + jeda harus muat dalam
	// batas waktu analisis (90 dtk), jadi satu permintaan yang menggantung tidak menghabiskannya.
	AttemptTimeout time.Duration

	mu sync.Mutex // melindungi penggantian Transport
}

// NewClient membuat klien dengan timeout bawaan.
func NewClient(githubToken, gitlabToken string, gitlabHosts []string) *Client {
	return &Client{
		HTTP:           &http.Client{Transport: newTransport()},
		GitHubToken:    githubToken,
		GitLabToken:    gitlabToken,
		GitLabHosts:    gitlabHosts,
		AttemptTimeout: 20 * time.Second,
	}
}

func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 20 * time.Second
	t.IdleConnTimeout = 30 * time.Second // koneksi menganggur jangan disimpan lama (NAT/Docker bisa memutusnya diam-diam)
	return t
}

// resetConnections membuang semua koneksi yang tersimpan dan memakai Transport baru.
//
// Klien HTTP/2 memakai SATU koneksi untuk semua permintaan ke host yang sama. Jika koneksi
// itu mati diam-diam (paket tidak pernah dibalas, mis. setelah jaringan/NAT Docker berubah),
// setiap permintaan berikutnya, termasuk percobaan ulang, menggantung di koneksi yang sama
// sampai timeout, sehingga analisis gagal "context deadline exceeded" walau GitHub sehat.
// Setelah sebuah percobaan gagal karena jaringan, percobaan berikutnya harus membuka
// koneksi baru.
func (c *Client) resetConnections() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.HTTP.Transport.(*http.Transport); ok {
		old.CloseIdleConnections()
	}
	c.HTTP = &http.Client{Transport: newTransport(), Timeout: c.HTTP.Timeout}
}

// httpClient: klien saat ini (bisa diganti resetConnections dari goroutine lain).
func (c *Client) httpClient() *http.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.HTTP
}

// ErrUnsupportedHost dikembalikan jika URL bukan GitHub/GitLab yang diizinkan.
var ErrUnsupportedHost = errors.New("host tidak didukung: hanya github.com, gitlab.com, atau host GitLab yang diizinkan")

// Parse mengurai URL repositori. Format yang diterima:
//
//	https://github.com/owner/repo
//	https://github.com/owner/repo/tree/branch
//	github.com/owner/repo.git
//	git@github.com:owner/repo.git
//	https://gitlab.com/group/subgroup/repo/-/tree/branch
func (c *Client) Parse(raw string) (*Repo, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("URL repositori kosong")
	}
	// Format SSH: git@host:owner/repo.git
	if strings.HasPrefix(s, "git@") {
		s = "https://" + strings.Replace(strings.TrimPrefix(s, "git@"), ":", "/", 1)
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("URL tidak valid: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	path := strings.Trim(u.Path, "/")
	path = strings.TrimSuffix(path, ".git")

	r := &Repo{Host: host}
	switch {
	case host == "github.com":
		r.Provider = "github"
		parts := strings.Split(path, "/")
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return nil, errors.New("URL GitHub harus berbentuk github.com/owner/repo")
		}
		r.Owner, r.Name = parts[0], strings.TrimSuffix(parts[1], ".git")
		if len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob") {
			r.Branch = parts[3]
		}
	case c.isGitLabHost(host):
		r.Provider = "gitlab"
		repoPath, rest, _ := strings.Cut(path, "/-/")
		parts := strings.Split(repoPath, "/")
		if len(parts) < 2 {
			return nil, errors.New("URL GitLab harus berbentuk gitlab.com/group/repo")
		}
		r.Owner = strings.Join(parts[:len(parts)-1], "/")
		r.Name = parts[len(parts)-1]
		if rp := strings.Split(rest, "/"); len(rp) >= 2 && (rp[0] == "tree" || rp[0] == "blob") {
			r.Branch = rp[1]
		}
	default:
		return nil, ErrUnsupportedHost
	}
	return r, nil
}

func (c *Client) isGitLabHost(host string) bool {
	if host == "gitlab.com" {
		return true
	}
	for _, h := range c.GitLabHosts {
		if strings.EqualFold(strings.TrimSpace(h), host) {
			return true
		}
	}
	return false
}

// Load mengambil metadata repositori dan seluruh pohon file.
func (c *Client) Load(ctx context.Context, r *Repo) error {
	switch r.Provider {
	case "github":
		return c.loadGitHub(ctx, r)
	case "gitlab":
		return c.loadGitLab(ctx, r)
	}
	return ErrUnsupportedHost
}

// ReadFile membaca isi satu file (dibatasi maxBytes).
func (c *Client) ReadFile(ctx context.Context, r *Repo, path string, maxBytes int64) (string, error) {
	var u string
	var hdr map[string]string
	switch r.Provider {
	case "github":
		u = fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/%s",
			url.PathEscape(r.Owner), url.PathEscape(r.Name), escapeSegments(r.Branch), escapeSegments(path))
		hdr = c.githubHeaders()
	case "gitlab":
		u = fmt.Sprintf("https://%s/api/v4/projects/%s/repository/files/%s/raw?ref=%s",
			r.Host, r.projectID, url.PathEscape(path), url.QueryEscape(r.Branch))
		hdr = c.gitlabHeaders()
	default:
		return "", ErrUnsupportedHost
	}
	resp, err := c.get(ctx, u, hdr)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("gagal membaca %s: HTTP %d", path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	return string(b), err
}

// ---------- GitHub ----------

func (c *Client) githubHeaders() map[string]string {
	h := map[string]string{
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
	}
	if c.GitHubToken != "" {
		h["Authorization"] = "Bearer " + c.GitHubToken
	}
	return h
}

func (c *Client) loadGitHub(ctx context.Context, r *Repo) error {
	var meta struct {
		DefaultBranch string `json:"default_branch"`
		Description   string `json:"description"`
		HTMLURL       string `json:"html_url"`
		Stars         int    `json:"stargazers_count"`
		Private       bool   `json:"private"`
	}
	api := fmt.Sprintf("https://api.github.com/repos/%s/%s", url.PathEscape(r.Owner), url.PathEscape(r.Name))
	if err := c.getJSON(ctx, api, c.githubHeaders(), &meta); err != nil {
		return err
	}
	if meta.Private {
		return errors.New("repositori bersifat private; RepoContainer hanya mendukung repositori publik")
	}
	if r.Branch == "" {
		r.Branch = meta.DefaultBranch
	}
	r.Description, r.WebURL, r.Stars = meta.Description, meta.HTMLURL, meta.Stars

	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	treeURL := fmt.Sprintf("%s/git/trees/%s?recursive=1", api, url.PathEscape(r.Branch))
	if err := c.getJSON(ctx, treeURL, c.githubHeaders(), &tree); err != nil {
		return fmt.Errorf("gagal mengambil struktur file: %w", err)
	}
	r.Truncated = tree.Truncated
	for _, t := range tree.Tree {
		if t.Type != "blob" && t.Type != "tree" {
			continue // abaikan submodule ("commit")
		}
		r.Entries = append(r.Entries, Entry{Path: t.Path, Type: t.Type, Size: t.Size})
	}
	return nil
}

// ---------- GitLab ----------

func (c *Client) gitlabHeaders() map[string]string {
	h := map[string]string{"Accept": "application/json"}
	if c.GitLabToken != "" {
		h["PRIVATE-TOKEN"] = c.GitLabToken
	}
	return h
}

func (c *Client) loadGitLab(ctx context.Context, r *Repo) error {
	var meta struct {
		ID            int    `json:"id"`
		DefaultBranch string `json:"default_branch"`
		Description   string `json:"description"`
		WebURL        string `json:"web_url"`
		Stars         int    `json:"star_count"`
		Visibility    string `json:"visibility"`
	}
	api := fmt.Sprintf("https://%s/api/v4/projects/%s", r.Host, url.PathEscape(r.FullName()))
	if err := c.getJSON(ctx, api, c.gitlabHeaders(), &meta); err != nil {
		return err
	}
	if meta.Visibility != "" && meta.Visibility != "public" {
		return errors.New("repositori tidak publik; RepoContainer hanya mendukung repositori publik")
	}
	if meta.DefaultBranch == "" && r.Branch == "" {
		return errors.New("repositori kosong (belum ada branch)")
	}
	if r.Branch == "" {
		r.Branch = meta.DefaultBranch
	}
	r.projectID = strconv.Itoa(meta.ID)
	r.Description, r.WebURL, r.Stars = meta.Description, meta.WebURL, meta.Stars

	const maxPages = 50 // 50 x 100 = 5000 entri
	page := "1"
	for i := 0; i < maxPages && page != ""; i++ {
		u := fmt.Sprintf("https://%s/api/v4/projects/%s/repository/tree?recursive=true&per_page=100&ref=%s&page=%s",
			r.Host, r.projectID, url.QueryEscape(r.Branch), page)
		resp, err := c.get(ctx, u, c.gitlabHeaders())
		if err != nil {
			return err
		}
		var items []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		err = decodeResponse(resp, &items)
		next := resp.Header.Get("X-Next-Page")
		if err != nil {
			return fmt.Errorf("gagal mengambil struktur file: %w", err)
		}
		for _, it := range items {
			if it.Type == "blob" || it.Type == "tree" {
				r.Entries = append(r.Entries, Entry{Path: it.Path, Type: it.Type})
			}
		}
		page = next
	}
	if page != "" {
		r.Truncated = true
	}
	return nil
}

// ---------- HTTP helper ----------

// get mengirim GET; gangguan jaringan sesaat (timeout, koneksi putus) dan 502/503/504
// dicoba ulang sampai 3 kali dengan jeda bertambah.
func (c *Client) get(ctx context.Context, u string, headers map[string]string) (*http.Response, error) {
	const attempts = 3
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(i) * 2 * time.Second):
			}
		}
		// Batas waktu per percobaan (termasuk membaca body): berlaku sampai body ditutup.
		actx, cancel := context.WithTimeout(ctx, c.attemptTimeout())
		req, err := http.NewRequestWithContext(actx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("User-Agent", "RepoContainer/1.0")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.httpClient().Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Timeout/koneksi putus: koneksi yang dipakai kemungkinan mati. Percobaan
			// berikutnya harus membuka koneksi baru, bukan memakai ulang yang sama.
			c.resetConnections()
			lastErr = err
			if actx.Err() == context.DeadlineExceeded {
				lastErr = fmt.Errorf("%s tidak membalas dalam %s", hostOf(u), c.attemptTimeout())
			}
			continue
		}
		switch resp.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if i < attempts-1 {
				resp.Body.Close()
				cancel()
				lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
				continue
			}
		}
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel, onErr: c.resetConnections}
		return resp, nil
	}
	return nil, lastErr
}

func (c *Client) attemptTimeout() time.Duration {
	if c.AttemptTimeout > 0 {
		return c.AttemptTimeout
	}
	return 20 * time.Second
}

// cancelBody melepas context percobaan saat body ditutup. Body yang putus/timeout di tengah
// jalan juga menandakan koneksi bermasalah: koneksinya diganti (onErr).
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	onErr  func()
	failed bool
}

func (b *cancelBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && !b.failed && b.onErr != nil {
		b.failed = true
		b.onErr()
	}
	return n, err
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Host
	}
	return "server"
}

func (c *Client) getJSON(ctx context.Context, u string, headers map[string]string, out any) error {
	resp, err := c.get(ctx, u, headers)
	if err != nil {
		return err
	}
	return decodeResponse(resp, out)
}

func decodeResponse(resp *http.Response, out any) error {
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errors.New("repositori/branch tidak ditemukan (pastikan URL benar dan repositori publik)")
	case resp.StatusCode == http.StatusConflict:
		return errors.New("repositori kosong")
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return errors.New("kena rate limit API; isi GITHUB_TOKEN / GITLAB_TOKEN di file .env lalu coba lagi")
	case resp.StatusCode != http.StatusOK:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func escapeSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
