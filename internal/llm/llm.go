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

func NewClient() *Client {
	return &Client{HTTP: &http.Client{Timeout: 180 * time.Second}}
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return "", Usage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.APIKey)

	resp, err := c.HTTP.Do(req)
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
