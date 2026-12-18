package validator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const portfolioHTML = `<!DOCTYPE html><html><head>
<link rel="stylesheet" href="/gfbs3-portfolio-demo/_next/static/chunks/a.css" data-precedence="next"/>
<link rel="preload" as="script" href="/gfbs3-portfolio-demo/_next/static/chunks/b.js"/>
<link rel="icon" href="/gfbs3-portfolio-demo/favicon.ico?x=1"/>
<link rel="canonical" href="https://example.com/"/>
<script src="/gfbs3-portfolio-demo/_next/static/chunks/c.js" async></script>
<script src="https://cdn.example.com/lib.js"></script>
<script>console.log("inline")</script>
</head><body><img src="/gfbs3-portfolio-demo/me.png" alt=""><img src="data:image/png;base64,AAA"><a href="/about">About</a></body></html>`

func TestAssetRefs(t *testing.T) {
	refs := assetRefs(portfolioHTML)
	var got []string
	for _, r := range refs {
		got = append(got, r.kind+" "+r.url)
	}
	want := "css /gfbs3-portfolio-demo/_next/static/chunks/a.css|js /gfbs3-portfolio-demo/_next/static/chunks/b.js|" +
		"img /gfbs3-portfolio-demo/favicon.ico?x=1|js /gfbs3-portfolio-demo/_next/static/chunks/c.js|js https://cdn.example.com/lib.js|" +
		"img /gfbs3-portfolio-demo/me.png"
	if strings.Join(got, "|") != want {
		t.Fatalf("refs:\n%s", strings.Join(got, "\n"))
	}
}

// Server meniru nginx yang menyajikan hasil export di root, padahal HTML berawalan basePath.
func brokenSite(withBase bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/" && withBase:
			http.Redirect(w, r, "/gfbs3-portfolio-demo/", http.StatusFound)
		case r.URL.Path == "/" || r.URL.Path == "/gfbs3-portfolio-demo/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(portfolioHTML))
		case withBase && strings.HasPrefix(r.URL.Path, "/gfbs3-portfolio-demo/"):
			w.Write([]byte("ok"))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestCheckAssetsBroken(t *testing.T) {
	srv := brokenSite(false)
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if rep.checked != 5 || len(rep.broken) != 5 || rep.page != "/" {
		t.Fatalf("rep = %+v", rep)
	}
	msg, logs := rep.failure("/gfbs3-portfolio-demo")
	if !strings.Contains(msg, "5 dari 5 aset") || !strings.Contains(logs, "404 /gfbs3-portfolio-demo/_next/static/chunks/a.css") ||
		!strings.Contains(logs, "berawalan /gfbs3-portfolio-demo/") || !strings.Contains(logs, "basePath dari konfigurasi build") {
		t.Fatalf("msg=%s\nlogs=%s", msg, logs)
	}
}

func TestCheckAssetsServedUnderBasePath(t *testing.T) {
	srv := brokenSite(true)
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.broken) != 0 || rep.checked != 5 || rep.page != "/gfbs3-portfolio-demo/" {
		t.Fatalf("rep = %+v", rep)
	}
	if msg, _ := rep.failure(""); msg != "" {
		t.Fatalf("tidak boleh gagal: %s", msg)
	}
}

// nginx tanpa "absolute_redirect off" mengalihkan ke http://host/… tanpa port publik.
func TestCheckAssetsAbsoluteRedirectLosesPort(t *testing.T) {
	inner := brokenSite(true)
	defer inner.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Location", "http://127.0.0.1/gfbs3-portfolio-demo/")
			w.WriteHeader(http.StatusFound)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if rep.page != "/gfbs3-portfolio-demo/" || len(rep.broken) != 0 || !strings.Contains(rep.redirect, "http://127.0.0.1/gfbs3-portfolio-demo/") {
		t.Fatalf("rep = %+v", rep)
	}
	if msg, logs := rep.failure(""); !strings.Contains(msg, "membuang port") || !strings.Contains(logs, "absolute_redirect off") {
		t.Fatalf("msg=%s logs=%s", msg, logs)
	}
}

// try_files … /index.html: aset yang tidak ada dijawab HTML 200; tetap harus dianggap rusak.
func TestCheckAssetsSPAFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gfbs3-portfolio-demo/me.png" {
			w.Header().Set("Content-Type", "image/png")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(portfolioHTML))
	}))
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	// 3 CSS/JS menjawab HTML → rusak; favicon & gambar tidak dinilai dari Content-Type.
	if len(rep.broken) != 3 || !strings.Contains(rep.broken[0], "200 /gfbs3-portfolio-demo/_next/static/chunks/a.css (berisi HTML, bukan CSS") {
		t.Fatalf("broken = %v", rep.broken)
	}
	if _, logs := rep.failure("/gfbs3-portfolio-demo"); !strings.Contains(logs, "berawalan /gfbs3-portfolio-demo/") {
		t.Fatalf("logs = %s", logs)
	}
}

func TestCheckAssetsNonHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	rep, err := checkAssets(context.Background(), srv.URL+"/")
	if err != nil || rep.checked != 0 || len(rep.broken) != 0 {
		t.Fatalf("API JSON tidak punya aset: %+v %v", rep, err)
	}
}
