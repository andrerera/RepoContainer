package generator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/llm"
)

// fakeAI meniru endpoint /chat/completions: membalas isi dari replies secara berurutan.
func fakeAI(t *testing.T, replies ...[]File) (*Generator, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := calls
		if i >= len(replies) {
			i = len(replies) - 1
		}
		calls++
		content, _ := json.Marshal(map[string]any{"files": replies[i], "notes": "runtime diganti ke alpine:3.20"})
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": string(content)}}},
		})
	}))
	t.Cleanup(srv.Close)
	g := New([]llm.Provider{{ID: "test", Label: "Test", BaseURL: srv.URL, APIKey: "k", Model: "model-uji:varian"}})
	return g, &calls
}

var (
	brokenDF = []File{{Path: "Dockerfile", Content: "FROM golang:1.21-alpine AS build\nFROM debian:bookworm-slim\n"}}
	fixedDF  = []File{{Path: "Dockerfile", Content: "FROM golang:1.21-alpine AS build\nFROM alpine:3.20\n"}}
	failure  = []BuildFailure{{Dockerfile: "Dockerfile", Runtime: true, Log: "exec /app/app: no such file or directory"}}
)

func TestFixRetriesWhenAINoChange(t *testing.T) {
	g, calls := fakeAI(t, brokenDF, fixedDF)
	res, err := g.Fix(context.Background(), &analyzer.Analysis{}, Options{}, brokenDF, failure)
	if err != nil {
		t.Fatal(err)
	}
	if *calls != 2 || strings.Join(res.Changed, ",") != "Dockerfile" || !strings.Contains(res.Files[0].Content, "alpine:3.20") {
		t.Fatalf("calls=%d changed=%v files=%+v", *calls, res.Changed, res.Files)
	}
}

func TestFixFailsWhenAINeverChanges(t *testing.T) {
	g, calls := fakeAI(t, brokenDF)
	_, err := g.Fix(context.Background(), &analyzer.Analysis{}, Options{}, brokenDF, failure)
	if err == nil || !strings.Contains(err.Error(), "tidak mengubah isi file") || *calls != 2 {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestChangedFilesIgnoresTrailingWhitespace(t *testing.T) {
	before := []File{{Path: "Dockerfile", Content: "FROM a\nRUN x\n"}, {Path: "nginx.conf", Content: "a"}}
	after := []File{{Path: "Dockerfile", Content: "FROM a  \r\nRUN x"}, {Path: "nginx.conf", Content: "b"}, {Path: "new.sh", Content: "x"}}
	if got := strings.Join(ChangedFiles(before, after), ","); got != "nginx.conf,new.sh" {
		t.Fatalf("changed = %s", got)
	}
}
