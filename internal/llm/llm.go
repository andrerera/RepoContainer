// Package llm adalah klien generik untuk API chat yang kompatibel dengan OpenAI
// (DeepSeek — langsung atau lewat gateway seperti SumoPod — atau provider lain dengan format yang sama).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Provider adalah konfigurasi satu penyedia LLM.
type Provider struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	BaseURL string `json:"baseUrl"`
	Model   string `json:"model"`
	APIKey  string `json:"-"`
}

// Configured bernilai true jika API key tersedia.
func (p Provider) Configured() bool { return p.APIKey != "" && p.BaseURL != "" && p.Model != "" }

// LoadProviders membaca konfigurasi provider dari environment variable.
func LoadProviders() []Provider {
	return []Provider{
		{
			ID: "deepseek", Label: "DeepSeek",
			BaseURL: env("DEEPSEEK_BASE_URL", "https://api.deepseek.com"),
			Model:   env("DEEPSEEK_MODEL", "deepseek-chat"),
			APIKey:  os.Getenv("DEEPSEEK_API_KEY"),
		},
		{
			ID: "custom", Label: env("LLM_LABEL", "Custom (OpenAI-compatible)"),
			BaseURL: os.Getenv("LLM_BASE_URL"),
			Model:   os.Getenv("LLM_MODEL"),
			APIKey:  os.Getenv("LLM_API_KEY"),
		},
	}
}

// Message adalah satu pesan chat.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Client memanggil endpoint /chat/completions.
type Client struct {
	HTTP *http.Client
}

// NewClient: setiap panggilan AI membuka koneksi baru (DisableKeepAlives). Jawaban non-stream
// bisa butuh 1–2 menit tanpa data apa pun, jadi koneksi mati tidak bisa dibedakan dari AI yang
// sedang berpikir; koneksi lama yang mati diam-diam (mis. setelah jaringan/NAT Docker berubah)
// akan membuat panggilan menggantung sampai 180 dtk. Biaya koneksi baru (~0,2 dtk TLS) kecil
// dibanding waktu jawaban AI.
func NewClient() *Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableKeepAlives = true
	return &Client{HTTP: &http.Client{Transport: t, Timeout: 180 * time.Second}}
}

// retryWindow: kegagalan koneksi dalam rentang ini sejak request dikirim (DNS, dial, TLS,
// koneksi direset sebelum ada balasan) diulang sekali. Kegagalan setelahnya tidak diulang:
// AI mungkin sudah memproses (dan menagih) permintaan itu.
const retryWindow = 10 * time.Second

func retryableConnErr(err error, elapsed time.Duration) bool {
	if err == nil || elapsed > retryWindow || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	return true
}

// Usage adalah jumlah token yang dipakai (jika dikembalikan provider).
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatJSON mengirim pesan dan meminta jawaban dalam format JSON object.
func (c *Client) ChatJSON(ctx context.Context, p Provider, msgs []Message, maxTokens int) (string, Usage, error) {
	body := map[string]any{
		"model":           p.Model,
		"messages":        msgs,
		"temperature":     0.2,
		"max_tokens":      maxTokens,
		"response_format": map[string]string{"type": "json_object"},
		"stream":          false,
	}
	buf, _ := json.Marshal(body)
	url := strings.TrimRight(p.BaseURL, "/") + "/chat/completions"
	send := func() (*http.Response, time.Duration, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
		start := time.Now()
		resp, err := c.HTTP.Do(req)
		return resp, time.Since(start), err
	}
	resp, elapsed, err := send()
	if retryableConnErr(err, elapsed) && ctx.Err() == nil {
		// Gangguan koneksi sesaat sebelum AI sempat memproses: coba sekali lagi.
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return "", Usage{}, ctx.Err()
		}
		resp, _, err = send()
	}
	if err != nil {
		return "", Usage{}, fmt.Errorf("gagal menghubungi %s: %w", p.Label, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return "", Usage{}, fmt.Errorf("%s mengembalikan HTTP %d: %s", p.Label, resp.StatusCode, truncate(string(raw), 400))
	}
	var out struct {
		Choices []struct {
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", Usage{}, fmt.Errorf("respons %s tidak valid: %w", p.Label, err)
	}
	if len(out.Choices) == 0 {
		return "", out.Usage, errors.New("respons tidak berisi jawaban")
	}
	ch := out.Choices[0]
	if ch.FinishReason == "length" {
		return ch.Message.Content, out.Usage, errors.New("jawaban terpotong karena batas max_tokens")
	}
	return ch.Message.Content, out.Usage, nil
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
