// RepoContainer: menerima URL repositori publik (GitHub/GitLab), menganalisis
// struktur, bahasa, dan dependency-nya, lalu menghasilkan Dockerfile beserta
// konfigurasi pendukung memakai AI (draf dari template internal disertakan ke AI).
package main

import (
	"archive/zip"
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/generator"
	"repocontainer/internal/llm"
	"repocontainer/internal/repo"
	"repocontainer/internal/validator"
)

//go:embed web
var webFS embed.FS

type server struct {
	repos *repo.Client
	gen   *generator.Generator
	val   *validator.Validator
}

func main() {
	loadDotEnv(".env")

	var gitlabHosts []string
	if h := os.Getenv("GITLAB_HOSTS"); h != "" {
		gitlabHosts = strings.Split(h, ",")
	}
	s := &server{
		repos: repo.NewClient(os.Getenv("GITHUB_TOKEN"), os.Getenv("GITLAB_TOKEN"), gitlabHosts),
		gen:   generator.New(llm.LoadProviders()),
		val: validator.New(validator.Config{
			Enabled:      strings.EqualFold(os.Getenv("BUILD_VALIDATION"), "true"),
			BuildTimeout: envDuration("BUILD_TIMEOUT", 10*time.Minute),
			MaxAttempts:  envInt("BUILD_MAX_ATTEMPTS", 3),
			GitHubToken:  os.Getenv("GITHUB_TOKEN"),
			GitLabToken:  os.Getenv("GITLAB_TOKEN"),

			RunEnabled:    !strings.EqualFold(os.Getenv("RUN_APP"), "false"),
			RunWait:       envDuration("RUN_WAIT", 90*time.Second),
			RunTTL:        envDuration("RUN_TTL", 15*time.Minute),
			RunMax:        envInt("RUN_MAX", 3),
			RunNetwork:    os.Getenv("RUN_NETWORK"),
			RunPublicHost: os.Getenv("RUN_PUBLIC_HOST"),
		}),
	}

	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/analyze", s.handleAnalyze)
	mux.HandleFunc("POST /api/generate", s.handleGenerate)
	mux.HandleFunc("POST /api/zip", s.handleZip)
	mux.HandleFunc("GET /api/features", s.handleFeatures)
	mux.HandleFunc("POST /api/validate", s.handleValidate)
	mux.HandleFunc("DELETE /api/runs/{name}", s.handleStopRun)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.Handle("GET /", http.FileServerFS(static))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           logRequests(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("RepoContainer berjalan di http://localhost:%s", port)
	for _, p := range s.gen.Providers {
		state := "belum dikonfigurasi"
		if p.Configured() {
			state = "siap (model " + p.Model + ")"
		}
		log.Printf("  provider %-8s : %s", p.ID, state)
	}
	ok, why := s.val.Available(context.Background())
	log.Printf("  validasi build    : %v (%s)", ok, why)
	if ok {
		log.Printf("  uji jalan (run)   : %v (container dihapus setelah %s)", s.val.RunAvailable(), s.val.RunTTL())
		go s.val.CleanupStale()
	}
	log.Fatal(srv.ListenAndServe())
}

// ---------- handler ----------

func (s *server) handleAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := readJSON(w, r, &req, 16<<10); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	rp, err := s.repos.Parse(req.URL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	if err := s.repos.Load(ctx, rp); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, analyzer.Analyze(ctx, s.repos, rp))
}

func (s *server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Analysis *analyzer.Analysis `json:"analysis"`
	}
	if err := readJSON(w, r, &req, 4<<20); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Analysis == nil {
		writeErr(w, http.StatusBadRequest, errors.New("analysis wajib diisi; jalankan analisis terlebih dahulu"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	res, err := s.gen.Generate(ctx, req.Analysis, generator.Options{})
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, generator.ErrNoAI) {
			status = http.StatusServiceUnavailable
		}
		log.Printf("generate %s gagal: %v", req.Analysis.Repo.FullName, err)
		writeErr(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) handleZip(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string           `json:"name"`
		Files []generator.File `json:"files"`
	}
	if err := readJSON(w, r, &req, 4<<20); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	name := safeName(req.Name)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-docker.zip"`)
	zw := zip.NewWriter(w)
	for _, f := range req.Files {
		p := path.Clean(strings.TrimPrefix(strings.ReplaceAll(f.Path, "\\", "/"), "/"))
		if p == "." || strings.HasPrefix(p, "..") {
			continue
		}
		fw, err := zw.Create(p)
		if err != nil {
			continue
		}
		fw.Write([]byte(f.Content))
	}
	zw.Close()
}

func (s *server) handleFeatures(w http.ResponseWriter, r *http.Request) {
	ok, why := s.val.Available(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ai":         map[string]any{"available": s.gen.Available()},
		"validation": map[string]any{"available": ok, "reason": why, "maxAttempts": s.val.MaxAttempts()},
		"run": map[string]any{
			"available":  ok && s.val.RunAvailable(),
			"ttlMinutes": int(s.val.RunTTL().Minutes()),
		},
	})
}

// handleStopRun menghentikan container demo hasil uji jalan.
func (s *server) handleStopRun(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !strings.HasPrefix(name, "rc-run-") || !s.val.StopRun(name) {
		writeErr(w, http.StatusNotFound, errors.New("container tidak ditemukan atau sudah dihentikan"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"stopped": true})
}

// handleValidate menjalankan docker build dan men-stream kemajuan sebagai NDJSON.
func (s *server) handleValidate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Analysis *analyzer.Analysis `json:"analysis"`
		Files    []generator.File   `json:"files"`
		AutoFix  bool               `json:"autoFix"`
		Run      bool               `json:"run"`
	}
	if err := readJSON(w, r, &req, 8<<20); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Analysis == nil || len(req.Files) == 0 {
		writeErr(w, http.StatusBadRequest, errors.New("analysis dan files wajib diisi"))
		return
	}
	if ok, why := s.val.Available(r.Context()); !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New(why))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, errors.New("streaming tidak didukung"))
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	enc := json.NewEncoder(w)
	var mu sync.Mutex
	finished := false
	emit := func(e validator.Event) {
		mu.Lock()
		defer mu.Unlock()
		if finished { // jangan menulis setelah handler selesai
			return
		}
		enc.Encode(e)
		flusher.Flush()
	}
	defer func() {
		mu.Lock()
		finished = true
		mu.Unlock()
	}()
	// Heartbeat: build (mis. Maven/npm) bisa lama tanpa output; tanpa data yang mengalir,
	// koneksi yang menganggur bisa diputus proxy sehingga build ikut dibatalkan.
	stopPing := make(chan struct{})
	defer close(stopPing)
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				emit(validator.Event{Type: "ping"})
			case <-stopPing:
				return
			case <-r.Context().Done():
				return
			}
		}
	}()
	err := s.val.Run(r.Context(), s.gen, validator.Request{
		Analysis: req.Analysis, Files: req.Files, AutoFix: req.AutoFix, Run: req.Run,
	}, emit)
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		log.Printf("validasi %s dibatalkan pengguna; build, image dan container demonya sudah dihentikan", req.Analysis.Repo.FullName)
		return
	}
	if err != nil {
		emit(validator.Event{Type: "error", Message: err.Error()})
	}
}

// ---------- helper ----------

func envDuration(k string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(k)); err == nil && d > 0 {
		return d
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func readJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return errors.New("body JSON tidak valid: " + err.Error())
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "repo"
	}
	return b.String()
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

// loadDotEnv membaca file .env sederhana (KEY=VALUE) tanpa menimpa env yang sudah ada.
func loadDotEnv(file string) {
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(strings.TrimPrefix(k, "export "))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
}
