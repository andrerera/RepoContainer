package validator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"repocontainer/internal/analyzer"
)

// Mirip golang-gin-realworld: v1 := r.Group("/api"); articles.Register(v1.Group("/articles")) dengan GET "/".
func TestEndpointCandidatesNestedGroups(t *testing.T) {
	code := &analyzer.CodeFacts{
		Routes:        []string{"/feed"},
		RoutePrefixes: []string{"/api", "/users", "/articles", "/tags"},
	}
	cands := endpointCandidates(code)
	idx := func(p string) int {
		for i, c := range cands {
			if c == p {
				return i
			}
		}
		return -1
	}
	for _, want := range []string{"/feed", "/api", "/api/articles", "/api/feed", "/api/articles/feed", "/docs", "/health"} {
		if idx(want) < 0 {
			t.Errorf("kandidat %s tidak ada: %v", want, cands)
		}
	}
	if idx("/api/articles") > idx("/docs") {
		t.Errorf("route dari kode harus dicoba sebelum path umum: %v", cands)
	}
	if len(cands) > maxEndpointProbes {
		t.Errorf("terlalu banyak kandidat: %d", len(cands))
	}
	code.Routes = append(code.Routes, "/logout", "/users/delete")
	for _, c := range endpointCandidates(code) {
		if strings.Contains(c, "logout") || strings.Contains(c, "delete") {
			t.Errorf("route yang mengubah state tidak boleh dicoba: %s", c)
		}
	}
}

func TestFindEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user":
			w.WriteHeader(http.StatusUnauthorized)
		case "/api/articles":
			w.Write([]byte(`{"articles":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	hit, ok := findEndpoint(context.Background(), srv.URL+"/", []string{"/api", "/api/user", "/api/articles", "/docs"})
	if !ok || hit.path != "/api/articles" || hit.status != 200 {
		t.Fatalf("hit = %+v %v", hit, ok)
	}
	hit, ok = findEndpoint(context.Background(), srv.URL, []string{"/api", "/api/user"})
	if !ok || hit.path != "/api/user" || hit.status != 401 {
		t.Fatalf("fallback 401: %+v %v", hit, ok)
	}
	if _, ok := findEndpoint(context.Background(), srv.URL, []string{"/x"}); ok {
		t.Fatal("tidak ada endpoint aktif")
	}
}

func TestCheckAssetsReportsFinalStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/auth/login?next=%2F", http.StatusFound)
		case "/auth/login":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<html><head><link rel="stylesheet" href="/static/app.css"></head></html>`))
		case "/static/app.css":
			w.Write([]byte("body{}"))
		}
	}))
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil || rep.status != 200 || rep.page != "/auth/login?next=%2F" || rep.checked != 1 || len(rep.broken) != 0 {
		t.Fatalf("rep = %+v %v", rep, err)
	}
}

func TestProbeNotes(t *testing.T) {
	n := strings.Join(probeNotes(probeResult{path: "/", status: 200, redirect: "302 → /auth/login?next=%2F"}), "\n")
	if !strings.Contains(n, "dialihkan (302 → /auth/login?next=%2F)") || strings.Contains(n, "base path") {
		t.Errorf("redirect login: %s", n)
	}
	n = strings.Join(probeNotes(probeResult{path: "/api/articles", status: 404, endpoint: "/api/articles", endpointStatus: 200}), "\n")
	if !strings.Contains(n, "Endpoint /api/articles membalas HTTP 200") || strings.Contains(n, "base path") {
		t.Errorf("endpoint: %s", n)
	}
	n = strings.Join(probeNotes(probeResult{path: "/repo/", status: 200}), "\n")
	if !strings.Contains(n, "base path") {
		t.Errorf("base path: %s", n)
	}
}
