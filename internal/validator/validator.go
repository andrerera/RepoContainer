// Package validator membuktikan bahwa Dockerfile hasil generate benar-benar bisa
// di-build: mengunduh source repositori, menaruh file hasil generate di atasnya,
// menjalankan `docker build`, lalu (opsional) meminta AI memperbaiki jika gagal.
package validator

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/generator"
)

// Config mengatur validasi build.
type Config struct {
	Enabled         bool
	BuildTimeout    time.Duration // batas waktu per docker build
	MaxAttempts     int           // jumlah percobaan total (build awal + perbaikan AI)
	MaxArchiveBytes int64         // batas ukuran source yang diekstrak
	GitHubToken     string
	GitLabToken     string

	// Smoke test: menjalankan container hasil build lalu menguji HTTP.
	RunEnabled    bool
	RunWait       time.Duration // batas waktu menunggu aplikasi merespons
	RunTTL        time.Duration // container demo dihapus otomatis setelah ini
	RunMax        int           // jumlah maksimum container demo yang hidup bersamaan
	RunNetwork    string        // kosong = deteksi otomatis
	RunPublicHost string        // host untuk link "Buka aplikasi" (default localhost)
}

// Validator menjalankan docker build lewat Docker CLI.
type Validator struct {
	cfg  Config
	http *http.Client
	busy chan struct{} // hanya satu validasi berjalan pada satu waktu
	runs runs
}

func New(cfg Config) *Validator {
	if cfg.BuildTimeout <= 0 {
		cfg.BuildTimeout = 10 * time.Minute
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.MaxArchiveBytes <= 0 {
		cfg.MaxArchiveBytes = 500 << 20
	}
	if cfg.RunWait <= 0 {
		cfg.RunWait = 90 * time.Second
	}
	if cfg.RunTTL <= 0 {
		cfg.RunTTL = 15 * time.Minute
	}
	if cfg.RunMax <= 0 {
		cfg.RunMax = 3
	}
	if cfg.RunPublicHost == "" {
		cfg.RunPublicHost = "localhost"
	}
	return &Validator{
		cfg:  cfg,
		http: &http.Client{Timeout: 5 * time.Minute},
		busy: make(chan struct{}, 1),
		runs: runs{items: map[string]*runInfo{}},
	}
}

// MaxAttempts mengembalikan jumlah percobaan maksimum.
func (v *Validator) MaxAttempts() int { return v.cfg.MaxAttempts }

// Available memeriksa apakah Docker daemon bisa dipakai.
func (v *Validator) Available(ctx context.Context) (bool, string) {
	if !v.cfg.Enabled {
		return false, "Validasi build dinonaktifkan (set BUILD_VALIDATION=true)."
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return false, "Docker CLI tidak ditemukan di server."
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		return false, "Docker daemon tidak dapat diakses (mount /var/run/docker.sock): " + lastLine(string(out))
	}
	return true, "Docker " + strings.TrimSpace(string(out))
}

// Event dikirim ke klien secara streaming (NDJSON).
type Event struct {
	Type       string           `json:"type"` // status | log | build | files | run | done | error | ping
	Message    string           `json:"message,omitempty"`
	Detail     string           `json:"detail,omitempty"`
	Attempt    int              `json:"attempt,omitempty"`
	Dockerfile string           `json:"dockerfile,omitempty"`
	Line       string           `json:"line,omitempty"`
	Build      *BuildResult     `json:"build,omitempty"`
	Run        *RunResult       `json:"run,omitempty"`
	Files      []generator.File `json:"files,omitempty"`
	Notes      string           `json:"notes,omitempty"`
	OK         bool             `json:"ok,omitempty"`
}

// BuildResult adalah hasil satu docker build.
type BuildResult struct {
	Dockerfile string  `json:"dockerfile"`
	Context    string  `json:"context"`
	OK         bool    `json:"ok"`
	Seconds    float64 `json:"seconds"`
	ImageSize  string  `json:"imageSize,omitempty"`
	Error      string  `json:"error,omitempty"`
	LogTail    string  `json:"-"`
	// NetRetried: build ini pengulangan otomatis setelah gangguan jaringan (bukan perbaikan AI).
	NetRetried bool   `json:"netRetried,omitempty"`
	image      string // tag image yang disimpan untuk dijalankan (kosong = sudah dihapus)
	exposed    string  // JSON .Config.ExposedPorts dari image
}

// Request adalah input satu sesi validasi.
type Request struct {
	Analysis *analyzer.Analysis
	Files    []generator.File
	AutoFix  bool
	Run      bool // jalankan container hasil build dan uji HTTP
	Options  generator.Options
}

// ErrBusy dikembalikan jika validasi lain sedang berjalan.
var ErrBusy = errors.New("validasi lain sedang berjalan, coba lagi sebentar lagi")

// busyWait: berapa lama permintaan baru menunggu slot validasi sebelum ErrBusy.
var busyWait = 20 * time.Second

// Run menjalankan siklus build → (perbaiki dengan AI → build ulang) sampai berhasil
// atau percobaan habis. Setiap kemajuan dikirim lewat emit.
func (v *Validator) Run(ctx context.Context, gen *generator.Generator, req Request, emit func(Event)) error {
	// Tunggu sebentar: validasi yang baru dibatalkan butuh beberapa detik untuk menghentikan
	// docker build dan membersihkan image/container sebelum slotnya lepas.
	wait := time.NewTimer(busyWait)
	defer wait.Stop()
	select {
	case v.busy <- struct{}{}:
		defer func() { <-v.busy }()
	case <-wait.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}

	emit(Event{Type: "status", Message: "Mengunduh source repositori…", Detail: req.Analysis.Repo.FullName + " @ " + req.Analysis.Repo.Branch})
	src, n, err := v.fetchSource(ctx, req.Analysis.Repo)
	if err != nil {
		return err
	}
	defer os.RemoveAll(src)
	emit(Event{Type: "status", Message: fmt.Sprintf("Source terunduh (%d file)", n)})

	// Dokumentasi dari validasi sebelumnya dibuat ulang di akhir; jangan ikut dikirim ke AI.
	var files []generator.File
	for _, f := range req.Files {
		if !IsGeneratedDocs(f) {
			files = append(files, f)
		}
	}
	var history []attemptNote
	maxAttempts := 1
	if req.AutoFix {
		maxAttempts = v.cfg.MaxAttempts
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := writeFiles(src, files); err != nil {
			return err
		}
		dockerfiles := dockerfilesOf(files)
		if len(dockerfiles) == 0 {
			return errors.New("tidak ada Dockerfile untuk di-build")
		}

		var failures []generator.BuildFailure
		runDF := ""
		var plan *composePlan
		if req.Run && v.RunAvailable() {
			runDF = primaryDockerfile(dockerfiles)
			plan = planCompose(files, dockerfiles)
		}
		keep := func(df string) bool { return df == runDF || plan.uses(df) }
		kept := map[string]BuildResult{} // Dockerfile → hasil build yang image-nya disimpan
		removeKept := func() {
			for _, b := range kept {
				removeImage(b.image)
			}
		}
		contexts := buildContexts(files)
		var builds []BuildResult
		for _, df := range dockerfiles {
			bctx := contextFor(df, contexts)
			detail := "Build bisa memakan beberapa menit (mengunduh image & dependency)"
			if bctx != path.Dir(df) {
				where := bctx + "/"
				if bctx == "." {
					where = "root repositori"
				}
				detail = "Build context dari docker-compose.yml: " + where + " · " + detail
			}
			emit(Event{Type: "status", Attempt: attempt, Dockerfile: df,
				Message: fmt.Sprintf("Percobaan %d/%d: docker build %s", attempt, maxAttempts, df),
				Detail:  detail})
			logLine := func(line string) {
				emit(Event{Type: "log", Attempt: attempt, Dockerfile: df, Line: line})
			}
			res := v.build(ctx, src, df, bctx, keep(df), logLine)
			if why := netFailure(res); why != "" && ctx.Err() == nil {
				// Gangguan jaringan sesaat: ulang build yang sama (layer selesai diambil dari cache)
				// tanpa memakai jatah perbaikan AI.
				failed := res
				failed.Error = "gangguan jaringan, diulang otomatis: " + why
				emit(Event{Type: "build", Attempt: attempt, Build: &failed})
				emit(Event{Type: "status", Attempt: attempt, Dockerfile: df,
					Message: fmt.Sprintf("Build %s gagal karena gangguan jaringan; diulang otomatis (tanpa memakai jatah perbaikan AI)…", df),
					Detail:  why})
				logLine(">>> Gangguan jaringan terdeteksi: " + why + " → build diulang")
				select {
				case <-time.After(5 * time.Second):
				case <-ctx.Done():
				}
				if ctx.Err() == nil {
					res = v.build(ctx, src, df, bctx, keep(df), logLine)
					res.NetRetried = true
				}
			}
			if res.image != "" {
				kept[df] = res
			}
			builds = append(builds, res)
			emit(Event{Type: "build", Attempt: attempt, Build: &res})
			if ctx.Err() != nil {
				removeKept()
				return ctx.Err()
			}
			if !res.OK {
				failures = append(failures, generator.BuildFailure{Dockerfile: df, Context: bctx, Log: res.LogTail})
			}
		}

		if len(failures) == 0 {
			msg := fmt.Sprintf("Semua Dockerfile berhasil di-build pada percobaan ke-%d.", attempt)
			var ran *RunResult
			if len(kept) > 0 {
				var run RunResult
				if plan != nil {
					run = v.runCompose(ctx, src, plan, kept, runDF, req.Analysis, emit)
				} else {
					b := kept[runDF]
					for df, other := range kept { // image lain tidak dipakai di mode satu container
						if df != runDF {
							removeImage(other.image)
						}
					}
					run = v.runApp(ctx, src, b, runDF, req.Analysis, emit)
				}
				if run.OK && (run.HTTPStatus >= 500 || run.AssetError != "") && req.AutoFix && attempt < maxAttempts {
					// Server hidup tetapi halaman utama error / tampil rusak: perlakukan sebagai kegagalan
					// runtime selama AI masih punya kesempatan memperbaiki (di percobaan terakhir dibiarkan hidup).
					v.StopRun(run.Container)
					run.OK, run.Container, run.URL, run.ExpiresAt = false, "", "", 0
					run.Services = markStopped(run.Services)
					if run.HTTPStatus >= 500 && run.Redirect != "" {
						run.Error = fmt.Sprintf("Aplikasi hidup tetapi halaman / dialihkan (%s) ke halaman yang membalas HTTP %d (error server).", run.Redirect, run.HTTPStatus)
					} else if run.HTTPStatus >= 500 {
						run.Error = fmt.Sprintf("Aplikasi hidup tetapi halaman / membalas HTTP %d (error server).", run.HTTPStatus)
					} else {
						run.Error = run.AssetError
					}
				}
				if ctx.Err() != nil {
					// Dibatalkan pengguna: demo yang sudah terlanjur hidup tidak dibiarkan sampai RUN_TTL.
					if run.Container != "" {
						v.StopRun(run.Container)
					}
					return ctx.Err()
				}
				emit(Event{Type: "run", Attempt: attempt, Run: &run})
				ran = &run
				switch {
				case run.OK && run.AssetError != "":
					msg += fmt.Sprintf(" Aplikasi merespons HTTP %d, tetapi sebagian aset halaman gagal dimuat (lihat hasil uji jalan).", run.HTTPStatus)
				case run.OK:
					msg += fmt.Sprintf(" Aplikasi berjalan dan merespons HTTP %d.", run.HTTPStatus)
				case req.AutoFix && attempt < maxAttempts:
					// Build lolos tetapi aplikasi gagal berjalan: minta AI memperbaiki konfigurasinya.
					failures = append(failures, generator.BuildFailure{Dockerfile: run.Dockerfile, Runtime: true,
						Log: run.Error + "\n\n" + run.Logs})
				default:
					msg += " Namun aplikasi gagal berjalan (lihat hasil uji jalan)."
				}
			}
			if len(failures) == 0 {
				// Dokumentasi hanya untuk hasil yang terbukti: build lolos dan (jika diuji) aplikasi hidup.
				if ran == nil || (ran.OK && ran.AssetError == "") {
					var dirs []string
					for _, b := range builds {
						dirs = append(dirs, b.Context)
					}
					doc := buildDocs(docsInput{Analysis: req.Analysis, Files: files, Builds: builds,
						Attempts: attempt, MaxAttempts: maxAttempts, Run: ran, History: history,
						Env: collectEnv(src, dirs...), Now: time.Now()})
					emit(Event{Type: "docs", Attempt: attempt, Files: []generator.File{doc},
						Message: "Dokumentasi " + DocsFile + " dibuat dari hasil validasi"})
					msg += " Dokumentasi " + DocsFile + " ditambahkan ke daftar file."
				}
				emit(Event{Type: "done", OK: true, Attempt: attempt, Message: msg})
				return nil
			}
		} else {
			removeKept() // ada Dockerfile yang gagal: image yang disimpan tidak dipakai
		}
		if attempt == maxAttempts {
			msg := fmt.Sprintf("Build gagal setelah %d percobaan.", attempt)
			if !req.AutoFix {
				msg = "Build gagal. Aktifkan perbaikan otomatis dengan AI untuk mencoba memperbaikinya."
			}
			emit(Event{Type: "done", OK: false, Attempt: attempt, Message: msg})
			return nil
		}

		if failures[0].Runtime {
			emit(Event{Type: "status", Attempt: attempt,
				Message: "Aplikasi gagal berjalan — mengirim log aplikasi ke AI untuk diperbaiki…",
				Detail:  fmt.Sprintf("Build sudah lolos; percobaan berikutnya: %d/%d", attempt+1, maxAttempts)})
		} else {
			emit(Event{Type: "status", Attempt: attempt,
				Message: "Build gagal — mengirim log error ke AI untuk diperbaiki…",
				Detail:  fmt.Sprintf("%d Dockerfile gagal; percobaan berikutnya: %d/%d", len(failures), attempt+1, maxAttempts)})
		}
		fixed, err := gen.Fix(ctx, req.Analysis, req.Options, files, failures)
		if ctx.Err() != nil {
			return ctx.Err() // dibatalkan pengguna, bukan kegagalan AI
		}
		if err != nil {
			emit(Event{Type: "done", OK: false, Attempt: attempt, Message: "Perbaikan otomatis gagal: " + err.Error()})
			return nil
		}
		history = append(history, attemptNote{Attempt: attempt, Problem: problemSummary(failures), Fix: fixed.Notes})
		files = fixed.Files
		emit(Event{Type: "files", Attempt: attempt + 1, Files: files, Notes: fixed.Notes,
			Message: "AI mengirim versi perbaikan (file diubah: " + strings.Join(fixed.Changed, ", ") + "); build ulang…"})
	}
	return nil
}

// problemSummary meringkas kegagalan satu percobaan untuk riwayat di dokumentasi.
func problemSummary(failures []generator.BuildFailure) string {
	var parts []string
	for _, f := range failures {
		if f.Runtime {
			parts = append(parts, "build lolos, tetapi aplikasi gagal berjalan: "+firstLine(f.Log))
		} else {
			parts = append(parts, "build `"+f.Dockerfile+"` gagal: "+lastErrorLine(f.Log))
		}
	}
	return strings.Join(parts, "; ")
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// lastErrorLine mengambil baris error paling informatif dari log build.
func lastErrorLine(log string) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.Contains(l, "ERROR") || strings.Contains(strings.ToLower(l), "error:") || strings.Contains(l, "not found") {
			return l
		}
	}
	return lastLine(log)
}

// build menjalankan `docker build` untuk satu Dockerfile dan men-stream lognya.
// Jika keep true dan build berhasil, image tidak dihapus (tag-nya ada di res.image).
func (v *Validator) build(ctx context.Context, src, dockerfile, ctxDir string, keep bool, onLine func(string)) BuildResult {
	res := BuildResult{Dockerfile: dockerfile, Context: ctxDir}
	tag := "repocontainer-validate:" + randomID()
	start := time.Now()

	bctx, cancel := context.WithTimeout(ctx, v.cfg.BuildTimeout)
	defer cancel()
	cmd := exec.CommandContext(bctx, "docker", "build", "--progress=plain",
		"-t", tag, "-f", filepath.Join(src, filepath.FromSlash(dockerfile)), filepath.Join(src, filepath.FromSlash(ctxDir)))
	cmd.Env = cleanCmdEnv(map[string]string{"DOCKER_BUILDKIT": "1"})
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw

	tail := newRing(150)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			tail.add(line)
			onLine(line)
		}
		io.Copy(io.Discard, pr)
	}()

	err := cmd.Start()
	if err == nil {
		err = cmd.Wait()
	}
	pw.Close()
	<-done
	res.Seconds = time.Since(start).Seconds()
	res.LogTail = tail.String()

	switch {
	case bctx.Err() == context.DeadlineExceeded:
		res.Error = fmt.Sprintf("build melebihi batas waktu %s", v.cfg.BuildTimeout)
	case err != nil:
		res.Error = firstErrorLine(res.LogTail, err)
	default:
		res.OK = true
		if out, e := exec.Command("docker", "image", "inspect", "-f", "{{.Size}}|{{json .Config.ExposedPorts}}", tag).Output(); e == nil {
			size, exposed, _ := strings.Cut(strings.TrimSpace(string(out)), "|")
			res.ImageSize = humanSize(size)
			res.exposed = exposed
		}
	}
	if keep && res.OK && ctx.Err() == nil {
		res.image = tag
		return res
	}
	// Bersihkan image hasil validasi agar tidak menumpuk.
	removeImage(tag)
	return res
}

// writeFiles menulis file hasil generate ke folder source (menimpa yang lama).
func writeFiles(root string, files []generator.File) error {
	for _, f := range files {
		p := path.Clean(f.Path)
		if p == "." || strings.HasPrefix(p, "..") || path.IsAbs(p) {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(f.Content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func dockerfilesOf(files []generator.File) []string {
	var out []string
	for _, f := range files {
		if path.Base(f.Path) == "Dockerfile" {
			out = append(out, f.Path)
		}
	}
	sort.Strings(out)
	return out
}

// ---------- helper ----------

type ring struct {
	lines []string
	max   int
}

func newRing(n int) *ring { return &ring{max: n} }

func (r *ring) add(s string) {
	r.lines = append(r.lines, s)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
}

func (r *ring) String() string { return strings.Join(r.lines, "\n") }

func firstErrorLine(log string, err error) string {
	lines := strings.Split(log, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "ERROR:") || strings.Contains(l, "ERROR: failed to") {
			return l
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(strings.ToLower(lines[i]), "error") {
			return strings.TrimSpace(lines[i])
		}
	}
	return err.Error()
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func randomID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func humanSize(bytesStr string) string {
	var n float64
	fmt.Sscanf(bytesStr, "%f", &n)
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", n/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", n/(1<<20))
	default:
		return fmt.Sprintf("%.0f KB", n/(1<<10))
	}
}
