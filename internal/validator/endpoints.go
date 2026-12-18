package validator

import (
	"context"
	"net/http"
	"strings"
	"time"

	"repocontainer/internal/analyzer"
)

// Aplikasi API sering tidak punya halaman "/" (HTTP 404). Agar link "Buka aplikasi" tetap
// berguna dan pengguna tahu API-nya benar-benar melayani request, RepoContainer mencoba
// beberapa endpoint GET: route yang ditulis di kode (digabung dengan prefix grup/router),
// lalu path umum (dokumentasi API, health check).

const maxEndpointProbes = 40

var commonEndpoints = []string{
	"/api", "/docs", "/swagger", "/swagger/index.html", "/swagger-ui.html", "/swagger-ui/index.html",
	"/api/docs", "/api-docs", "/redoc", "/health", "/healthz", "/api/health", "/actuator/health", "/ping",
	"/api/ping", "/status",
}

// endpointCandidates menyusun path yang dicoba, dari yang paling mungkin berisi data nyata.
func endpointCandidates(code *analyzer.CodeFacts) []string {
	seen := map[string]bool{"/": true, "": true}
	var out []string
	add := func(p string) {
		p = "/" + strings.Trim(strings.ReplaceAll(p, "//", "/"), "/")
		low := strings.ToLower(p)
		// GET saja, tetapi hindari route yang namanya mengubah state.
		if seen[p] || strings.Contains(low, "logout") || strings.Contains(low, "delete") ||
			strings.Contains(low, "remove") || strings.Contains(low, "reset") || strings.Contains(low, "signout") {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if code != nil {
		routes := append([]string{""}, code.Routes...)
		for _, r := range code.Routes {
			add(r)
		}
		for _, p := range code.RoutePrefixes {
			for _, r := range routes {
				add(p + r)
			}
		}
		// Grup bertingkat (r.Group("/api") lalu v1.Group("/articles")): prefix "luar" seperti /api atau
		// /v1 dipasangkan dengan prefix lain sebagai "dalam".
		for _, outer := range code.RoutePrefixes {
			if !outerPrefix(outer) {
				continue
			}
			for _, r := range routes {
				for _, inner := range code.RoutePrefixes {
					if inner != outer && !outerPrefix(inner) {
						add(outer + inner + r)
					}
				}
			}
		}
		if len(out) > maxEndpointProbes-len(commonEndpoints) {
			out = out[:maxEndpointProbes-len(commonEndpoints)]
		}
	}
	for _, p := range commonEndpoints {
		add(p)
	}
	return out
}

// outerPrefix: prefix yang biasanya membungkus grup lain (/api, /api/v1, /v2).
func outerPrefix(p string) bool {
	seg := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2)[0]
	return seg == "api" || len(seg) >= 2 && seg[0] == 'v' && seg[1] >= '0' && seg[1] <= '9'
}

type endpointHit struct {
	path   string
	status int
}

// findEndpoint mencoba kandidat di base (mis. "http://ip:port") dan mengembalikan endpoint pertama
// yang membalas 2xx; jika tidak ada, yang pertama membalas 401/403 (ada tetapi butuh login).
func findEndpoint(ctx context.Context, base string, cands []string) (endpointHit, bool) {
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var auth *endpointHit
	for _, p := range cands {
		if ctx.Err() != nil {
			break
		}
		st, err := fetchStatus(ctx, client, strings.TrimSuffix(base, "/")+p)
		if err != nil {
			continue
		}
		if st >= 200 && st < 300 {
			return endpointHit{p, st}, true
		}
		if (st == 401 || st == 403) && auth == nil {
			auth = &endpointHit{p, st}
		}
	}
	if auth != nil {
		return *auth, true
	}
	return endpointHit{}, false
}
