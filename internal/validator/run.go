package validator

// Smoke test: setelah build lolos, image utama dijalankan sebagai container lalu
// diuji lewat HTTP untuk membuktikan aplikasinya benar-benar hidup. Container
// dibatasi resource-nya, port hanya dibuka di 127.0.0.1 host, dan dihapus otomatis
// setelah RunTTL (atau saat pengguna menekan "Hentikan").

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"repocontainer/internal/analyzer"
)

// RunResult adalah hasil menjalankan container hasil build.
type RunResult struct {
	OK         bool     `json:"ok"`
	Dockerfile string   `json:"dockerfile"`
	Container  string   `json:"container,omitempty"`
	URL        string   `json:"url,omitempty"`
	Port       string   `json:"port,omitempty"`
	HTTPStatus int      `json:"httpStatus,omitempty"`
	Seconds    float64  `json:"seconds"`
	ExpiresAt  int64    `json:"expiresAt,omitempty"` // unix milidetik
	Error      string   `json:"error,omitempty"`
	Logs       string   `json:"logs,omitempty"`
	Notes      []string `json:"notes,omitempty"`
	// AssetError: halaman termuat tetapi CSS/JS/gambar yang dirujuknya gagal (tampilan rusak).
	AssetError string `json:"assetError,omitempty"`
	// Redirect: "/" dialihkan (mis. "302 → /auth/login"); HTTPStatus adalah status halaman tujuan.
	Redirect string `json:"redirect,omitempty"`
	// Endpoint: "/" tidak ada (404) tetapi endpoint ini aktif; URL menunjuk ke sini.
	Endpoint string `json:"endpoint,omitempty"`

	Mode     string          `json:"mode,omitempty"`     // "container" | "compose"
	Services []ServiceResult `json:"services,omitempty"` // mode compose: hasil per service yang di-build
}

// ServiceResult adalah hasil uji HTTP satu service di mode compose.
type ServiceResult struct {
	Name       string `json:"name"`
	Dockerfile string `json:"dockerfile"`
	OK         bool   `json:"ok"`
	URL        string `json:"url,omitempty"`
	Port       string `json:"port,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Error      string `json:"error,omitempty"`
}

type runInfo struct {
	name     string   // nama container (mode container) atau nama project compose
	compose  bool     // true = project docker compose
	images   []string // image hasil validasi yang dipakai (dihapus saat berhenti)
	networks []string // jaringan yang disambungkan ke container RepoContainer (mode compose)
	started  time.Time
	timer    *time.Timer
}

type runs struct {
	mu      sync.Mutex
	items   map[string]*runInfo
	netOnce sync.Once
	network string
}

const runLabel = "repocontainer.run=1"

// RunAvailable menyatakan apakah fitur menjalankan container aktif.
func (v *Validator) RunAvailable() bool { return v.cfg.Enabled && v.cfg.RunEnabled }

// RunTTL mengembalikan berapa lama container demo dibiarkan hidup.
func (v *Validator) RunTTL() time.Duration { return v.cfg.RunTTL }

// runApp menjalankan satu image (mode container) lalu menunggu sampai aplikasi merespons
// HTTP. Env diambil dari file .env/.env.example di repositori. Jika gagal, container dan
// image langsung dihapus.
func (v *Validator) runApp(ctx context.Context, src string, b BuildResult, dockerfile string, a *analyzer.Analysis, emit func(Event)) RunResult {
	res := RunResult{Dockerfile: dockerfile, Mode: "container"}
	st := stackFor(a, dockerfile)
	if len(st.Services) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf(
			"Aplikasi ini memakai %s, tetapi docker-compose.yml hasil generate tidak mendefinisikannya, jadi uji ini hanya menjalankan container aplikasi.",
			strings.Join(st.Services, ", ")))
	}

	port := pickPort(b.exposed, st.Port)
	if port == "" {
		removeImage(b.image)
		res.Error = "Image tidak punya EXPOSE, jadi port aplikasi tidak diketahui dan uji HTTP dilewati."
		return res
	}
	res.Port = port

	v.makeRoom()
	name := "rc-run-" + randomID()
	args := []string{"run", "-d", "--name", name, "--label", runLabel,
		"--memory", "1g", "--cpus", "2", "--pids-limit", "512",
		"--security-opt", "no-new-privileges"}

	// Env dari file contoh di repositori (root + folder build context); secret kosong diisi nilai demo.
	env := collectEnv(src, b.Context, path.Dir(dockerfile))
	if filled := fillEnv(env, nil); len(env) > 0 {
		envPath := filepath.Join(src, ".rc-run.env")
		if err := writeEnvFile(envPath, env); err == nil {
			args = append(args, "--env-file", envPath)
			res.Notes = append(res.Notes, envNote(len(env), filled))
		}
	}
	// Alamat localhost:PORT yang di-hardcode di frontend: pasang demo di port host yang sama.
	bind := "127.0.0.1::" + port
	pinned := ""
	var pinNotes []string
	if refs := findLocalRefs(src); len(refs) > 0 {
		fixed, notes := v.choosePins(planPortPins(refs, []pinTarget{{ContainerPort: port}}),
			func(string) string { return "container demo" })
		pinNotes = notes
		if hp := fixed[""]; hp != "" {
			pinned, bind = hp, "127.0.0.1:"+hp+":"+port
		}
	}
	args = append(args, "-e", "PORT="+port, "-p", bind)
	bindIdx := len(args) - 1
	network := v.network()
	if network != "" {
		args = append(args, "--network", network)
	}
	args = append(args, b.image)

	emit(Event{Type: "status", Message: "Menjalankan container…", Detail: fmt.Sprintf("docker run · port %s · batas 1 GB RAM / 2 CPU", port)})
	dockerRun := func() (string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Env = cleanCmdEnv(nil)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := dockerRun()
	if err != nil && pinned != "" && portBindError(out) && ctx.Err() == nil {
		// Port tetap dipakai program di luar Docker: ulang dengan port acak.
		exec.Command("docker", "rm", "-f", name).Run()
		args[bindIdx] = "127.0.0.1::" + port
		pinNotes = replacePinNote(pinNotes, pinned)
		out, err = dockerRun()
	}
	if err != nil {
		exec.Command("docker", "rm", "-f", name).Run()
		removeImage(b.image)
		res.Error = "docker run gagal: " + lastLine(out)
		return res
	}
	res.Notes = append(res.Notes, pinNotes...)
	res.Container = name
	v.track(&runInfo{name: name, images: []string{b.image}, started: time.Now()})

	pr := v.probe(ctx, name, port, network, "aplikasi", hintsFor(st), emit)
	res.Seconds = pr.seconds
	if pr.err != nil {
		res.Error, res.Logs = pr.err.Error(), pr.logs
		v.StopRun(name)
		res.Container = ""
		return res
	}
	res.OK, res.HTTPStatus, res.Logs, res.AssetError = true, pr.status, pr.logs, pr.assetErr
	res.Redirect, res.Endpoint = pr.redirect, pr.endpoint
	if pr.hostPort != "" {
		res.URL = v.publicURL(pr.hostPort) + strings.TrimPrefix(pr.path, "/")
	}
	res.Notes = append(res.Notes, probeNotes(pr)...)
	res.ExpiresAt = v.scheduleStop(name)
	return res
}

type probeResult struct {
	status   int
	hostPort string
	path     string // path halaman yang dibuka "Buka aplikasi" ("/" atau basePath)
	seconds  float64
	logs     string
	err      error
	assetErr string // halaman termuat tetapi aset CSS/JS/gambar gagal
	assetLog string

	redirect       string // "302 → /login": / dialihkan; status di atas milik halaman tujuan
	endpoint       string // / 404: endpoint GET yang ditemukan aktif (mis. /api/articles)
	endpointStatus int
}

// probe menunggu satu container (id/nama) merespons HTTP di port-nya. Log container
// di-stream selama menunggu. Saat gagal, log dibaca untuk mencari petunjuk port.
// probeHints: fakta analisis yang membantu menilai respons aplikasi.
type probeHints struct {
	basePath string              // sub-path situs (stack.info.basePath)
	code     *analyzer.CodeFacts // route/prefix dari kode, untuk mencari endpoint API
}

func hintsFor(st analyzer.Stack) probeHints {
	return probeHints{basePath: st.Info["basePath"], code: st.Code}
}

func (v *Validator) probe(ctx context.Context, id, port, network, label string, hints probeHints, emit func(Event)) probeResult {
	basePath := hints.basePath
	pr := probeResult{path: "/"}
	pr.hostPort = publishedPort(id, port)
	target := ""
	if network != "" {
		if ip := containerIP(id, network); ip != "" {
			target = "http://" + ip + ":" + port + "/"
		}
	}
	if target == "" && pr.hostPort != "" {
		target = "http://127.0.0.1:" + pr.hostPort + "/"
	}
	if target == "" {
		// Container yang sudah mati tidak punya IP/port: laporkan sebagai crash beserta lognya.
		if state, code := containerState(id); state == "exited" || state == "dead" {
			pr.err = fmt.Errorf("Container berhenti dengan exit code %d sesaat setelah start. Lihat log aplikasi di bawah.", code)
		} else {
			pr.err = errors.New("Alamat container tidak bisa ditentukan.")
		}
		pr.logs = tailLines(containerLogs(id, 300), 40)
		return pr
	}

	// Stream log selama menunggu, supaya pengguna melihat proses start-up.
	logCtx, stopLogs := context.WithCancel(ctx)
	logsDone := make(chan struct{})
	go func() {
		defer close(logsDone)
		streamLogs(logCtx, id, func(l string) { emit(Event{Type: "log", Line: "[" + label + "] " + l}) })
	}()

	start := time.Now()
	var body string
	pr.status, body, pr.err = v.waitHTTP(ctx, id, target, func(waited time.Duration) {
		emit(Event{Type: "status", Message: fmt.Sprintf("Menunggu %s merespons di port %s…", label, port),
			Detail: fmt.Sprintf("%.0f dtk · batas %s", waited.Seconds(), v.cfg.RunWait)})
	})
	stopLogs()
	<-logsDone
	pr.seconds = time.Since(start).Seconds()

	if pr.err != nil {
		full := containerLogs(id, 300)
		if hint := portHint(full, port); hint != "" && !strings.Contains(pr.err.Error(), "hanya listen di") {
			pr.err = errors.New(pr.err.Error() + " " + hint)
		}
		pr.logs = tailLines(full, 40)
	} else if pr.status >= 500 {
		// Server hidup tetapi error: body respons + log container jadi bahan diagnosis.
		pr.logs = tailLines(containerLogs(id, 300), 25)
		if body != "" {
			pr.logs = fmt.Sprintf("Respons HTTP %d di /:\n%s\n\n%s", pr.status, body, pr.logs)
		}
	} else {
		v.probeAssets(ctx, id, target, basePath, &pr, emit)
		switch {
		case pr.status >= 500:
			// / dialihkan ke halaman yang error (mis. /login membalas 500).
			pr.logs = fmt.Sprintf("Redirect %s berakhir dengan HTTP %d.\n\n%s", pr.redirect, pr.status, tailLines(containerLogs(id, 300), 25))
		case pr.status == 404:
			emit(Event{Type: "status", Message: "Halaman / tidak ada; mencari endpoint yang aktif…"})
			cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			if hit, ok := findEndpoint(cctx, target, endpointCandidates(hints.code)); ok {
				pr.endpoint, pr.endpointStatus = hit.path, hit.status
				if hit.status < 300 {
					pr.path = hit.path
				}
			}
			cancel()
		}
	}
	return pr
}

// probeAssets memeriksa apakah halaman benar-benar tampil: aset yang dirujuk HTML harus termuat.
// Jika / membalas 404 tetapi situsnya punya basePath, halaman di basePath yang diperiksa.
func (v *Validator) probeAssets(ctx context.Context, id, target, basePath string, pr *probeResult, emit func(Event)) {
	emit(Event{Type: "status", Message: "Memeriksa aset halaman (CSS/JS/gambar)…"})
	page := target
	if pr.status == 404 && basePath != "" {
		alt := strings.TrimSuffix(target, "/") + basePath + "/"
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, err := fetchStatus(cctx, &http.Client{Timeout: 5 * time.Second}, alt)
		cancel()
		if err == nil && st < 400 {
			page, pr.status, pr.path = alt, st, basePath+"/"
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	rep, err := checkAssets(cctx, page)
	if err != nil {
		return // gagal memuat ulang halaman: tidak cukup bukti untuk menyatakan aset rusak
	}
	if pr.status >= 300 && pr.status < 400 && rep.status != 0 {
		// Yang dilihat pengguna adalah halaman tujuan redirect, jadi statusnya yang dilaporkan.
		pr.redirect = fmt.Sprintf("%d → %s", pr.status, rep.page)
		pr.status = rep.status
	}
	if pr.path == "/" && basePath != "" && strings.HasPrefix(rep.page, basePath+"/") {
		// / dialihkan ke base path (mis. /repo/): link Buka aplikasi langsung ke sana. Redirect lain
		// (mis. ke halaman login) tidak dipakai: browser akan mengikutinya sendiri dari /.
		pr.path = rep.page
	}
	if msg, logs := rep.failure(basePath); msg != "" {
		pr.assetErr = msg
		pr.assetLog = logs
		pr.logs = logs + "\n" + tailLines(containerLogs(id, 300), 15)
	}
}

func (v *Validator) publicURL(hostPort string) string {
	return fmt.Sprintf("http://%s:%s/", v.cfg.RunPublicHost, hostPort)
}

// scheduleStop memasang penghapusan otomatis setelah RunTTL; mengembalikan waktu kedaluwarsa (unix ms).
func (v *Validator) scheduleStop(name string) int64 {
	v.setTimer(name, time.AfterFunc(v.cfg.RunTTL, func() { v.StopRun(name) }))
	return time.Now().Add(v.cfg.RunTTL).UnixMilli()
}

// probeNotes menjelaskan hasil uji jalan satu service kepada pengguna.
func probeNotes(pr probeResult) []string {
	var out []string
	if pr.redirect != "" {
		out = append(out, fmt.Sprintf("Halaman / dialihkan (%s) dan halaman tujuannya membalas HTTP %d.", pr.redirect, pr.status))
	}
	switch {
	case pr.status >= 500:
		out = append(out, fmt.Sprintf("Server hidup tetapi halamannya membalas HTTP %d (error server). Cek log aplikasi.", pr.status))
	case pr.status == 404 && pr.endpoint != "" && pr.endpointStatus < 300:
		out = append(out, fmt.Sprintf("Halaman / tidak ada (HTTP 404), wajar untuk API. Endpoint %s membalas HTTP %d, jadi link Buka aplikasi membuka endpoint itu.",
			pr.endpoint, pr.endpointStatus))
	case pr.status == 404 && pr.endpoint != "":
		out = append(out, fmt.Sprintf("Halaman / tidak ada (HTTP 404). Endpoint %s ada tetapi butuh login (HTTP %d).", pr.endpoint, pr.endpointStatus))
	case pr.status == 404:
		out = append(out, "Server hidup; halaman / memang tidak ada (HTTP 404) dan tidak ada endpoint GET umum yang membalas. Coba endpoint lain dari aplikasi ini.")
	}
	if pr.path != "/" && pr.path != "" && pr.endpoint == "" {
		out = append(out, "Situs disajikan di "+pr.path+" (base path dari konfigurasi build), jadi link Buka aplikasi langsung membuka path itu.")
	}
	if pr.assetErr != "" {
		out = append(out, pr.assetErr)
	}
	return out
}

func envNote(n int, filled []string) string {
	s := fmt.Sprintf("Env diambil dari file .env/.env.example di repositori (%d variabel).", n)
	if len(filled) > 0 {
		s += " Diisi nilai demo karena kosong/wajib: " + strings.Join(filled, ", ") + "."
	}
	return s
}

var (
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	tagRe         = regexp.MustCompile(`<[^>]+>`)
	spaceRe       = regexp.MustCompile(`[ \t\r\f\v]+`)
	blankLinesRe  = regexp.MustCompile(`\n\s*\n+`)
)

// bodyText mengubah body respons (sering HTML halaman error) menjadi teks ringkas.
func bodyText(data []byte) string {
	s := scriptStyleRe.ReplaceAllString(string(data), " ")
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = spaceRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(blankLinesRe.ReplaceAllString(s, "\n"))
	if len(s) > 3000 {
		s = s[:3000] + " …"
	}
	return s
}

// localGrace: berapa lama log "listen di localhost" harus bertahan (tanpa respons HTTP)
// sebelum uji dihentikan lebih awal.
var localGrace = 8 * time.Second

// waitHTTP mengirim GET ke target sampai ada respons, container mati, atau waktu habis.
// Untuk respons 5xx, body (teks ringkas) ikut dikembalikan sebagai bahan diagnosis.
func (v *Validator) waitHTTP(ctx context.Context, name, target string, tick func(time.Duration)) (status int, body string, err error) {
	client := &http.Client{
		Timeout:       3 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	deadline := start.Add(v.cfg.RunWait)
	lastTick := time.Time{}
	lastLogCheck, localSince := time.Time{}, time.Time{}
	for {
		if state, code := containerState(name); state == "exited" || state == "dead" {
			if code == 0 {
				return 0, "", errors.New("Container langsung selesai (exit 0). Sepertinya ini bukan aplikasi server, atau perintah CMD salah.")
			}
			return 0, "", fmt.Errorf("Container berhenti dengan exit code %d sebelum sempat merespons. Lihat log aplikasi di bawah.", code)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		resp, reqErr := client.Do(req)
		if reqErr == nil {
			if resp.StatusCode >= 500 {
				data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
				body = bodyText(data)
			}
			resp.Body.Close()
			return resp.StatusCode, body, nil
		}
		if ctx.Err() != nil {
			return 0, "", ctx.Err()
		}
		// Server yang menulis "listen di localhost:PORT" di log tidak akan pernah terjangkau:
		// hentikan lebih awal daripada menunggu RunWait habis. Hanya bila koneksi langsung
		// ditolak/diputus (bukan timeout), karena server yang lambat merespons bisa saja hidup.
		var ne net.Error
		timedOut := errors.As(reqErr, &ne) && ne.Timeout()
		if timedOut {
			localSince = time.Time{}
		} else if time.Since(lastLogCheck) >= 2*time.Second {
			lastLogCheck = time.Now()
			if addr := localOnlyListen(containerLogs(name, 200)); addr == "" {
				localSince = time.Time{}
			} else if localSince.IsZero() {
				localSince = time.Now()
			} else if time.Since(localSince) >= localGrace {
				return 0, "", fmt.Errorf("Aplikasi %s (terlihat di log); uji dihentikan lebih awal.", localHint(addr))
			}
		}
		if time.Now().After(deadline) {
			return 0, "", fmt.Errorf("Aplikasi tidak merespons dalam %s. Pastikan aplikasi listen di 0.0.0.0 (bukan localhost) pada port yang di-EXPOSE.", v.cfg.RunWait)
		}
		if time.Since(lastTick) >= 3*time.Second {
			tick(time.Since(start))
			lastTick = time.Now()
		}
		select {
		case <-ctx.Done():
			return 0, "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// StopRun menghentikan container demo beserta image-nya. false jika tidak dikenal.
func (v *Validator) StopRun(name string) bool {
	v.runs.mu.Lock()
	info, ok := v.runs.items[name]
	delete(v.runs.items, name)
	v.runs.mu.Unlock()
	if !ok {
		return false
	}
	if info.timer != nil {
		info.timer.Stop()
	}
	if info.compose {
		self := selfContainer()
		for _, n := range info.networks {
			if self != "" {
				exec.Command("docker", "network", "disconnect", "-f", n, self).Run()
			}
		}
		removeComposeProject(name)
	} else {
		exec.Command("docker", "rm", "-f", name).Run()
	}
	for _, img := range info.images {
		removeImage(img)
	}
	return true
}

// removeComposeProject menghapus semua container, volume, dan jaringan milik satu project
// compose berdasarkan label (tidak butuh file compose-nya lagi).
func removeComposeProject(project string) {
	label := "label=com.docker.compose.project=" + project
	if out, err := exec.Command("docker", "ps", "-aq", "--filter", label).Output(); err == nil {
		if ids := strings.Fields(string(out)); len(ids) > 0 {
			exec.Command("docker", append([]string{"rm", "-f", "-v"}, ids...)...).Run()
		}
	}
	if out, err := exec.Command("docker", "volume", "ls", "-q", "--filter", label).Output(); err == nil {
		for _, id := range strings.Fields(string(out)) {
			exec.Command("docker", "volume", "rm", "-f", id).Run()
		}
	}
	if out, err := exec.Command("docker", "network", "ls", "-q", "--filter", label).Output(); err == nil {
		for _, id := range strings.Fields(string(out)) {
			exec.Command("docker", "network", "rm", id).Run()
		}
	}
}

// selfContainer mengembalikan ID container RepoContainer jika berjalan di dalam Docker.
func selfContainer() string {
	if _, err := os.Stat("/.dockerenv"); err != nil {
		return ""
	}
	h, _ := os.Hostname()
	return h
}

// CleanupStale menghapus container/image sisa proses sebelumnya (mis. setelah restart).
func (v *Validator) CleanupStale() {
	if out, err := exec.Command("docker", "ps", "-aq", "--filter", "label="+runLabel).Output(); err == nil {
		for _, id := range strings.Fields(string(out)) {
			exec.Command("docker", "rm", "-f", id).Run()
		}
	}
	// Project compose demo (nama diawali rc-run-).
	if out, err := exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project",
		"--format", `{{.Label "com.docker.compose.project"}}`).Output(); err == nil {
		seen := map[string]bool{}
		self := selfContainer()
		for _, p := range strings.Fields(string(out)) {
			if strings.HasPrefix(p, "rc-run-") && !seen[p] {
				seen[p] = true
				if self != "" {
					exec.Command("docker", "network", "disconnect", "-f", p+"_default", self).Run()
				}
				removeComposeProject(p)
			}
		}
	}
	if out, err := exec.Command("docker", "images", "-q", "repocontainer-validate").Output(); err == nil {
		for _, id := range strings.Fields(string(out)) {
			exec.Command("docker", "image", "rm", "-f", id).Run()
		}
	}
}

func (v *Validator) track(info *runInfo) {
	v.runs.mu.Lock()
	v.runs.items[info.name] = info
	v.runs.mu.Unlock()
}

func (v *Validator) setTimer(name string, t *time.Timer) {
	v.runs.mu.Lock()
	defer v.runs.mu.Unlock()
	if info, ok := v.runs.items[name]; ok {
		info.timer = t
	} else {
		t.Stop()
	}
}

// makeRoom menghentikan container demo tertua jika jumlahnya sudah mencapai batas.
func (v *Validator) makeRoom() {
	for {
		v.runs.mu.Lock()
		if len(v.runs.items) < v.cfg.RunMax {
			v.runs.mu.Unlock()
			return
		}
		var oldest *runInfo
		for _, r := range v.runs.items {
			if oldest == nil || r.started.Before(oldest.started) {
				oldest = r
			}
		}
		v.runs.mu.Unlock()
		v.StopRun(oldest.name)
	}
}

// network menentukan jaringan Docker untuk container demo. Saat RepoContainer sendiri
// berjalan di dalam container, container demo dipasang ke jaringan yang sama agar
// bisa dihubungi langsung (127.0.0.1 di dalam container bukan milik host).
func (v *Validator) network() string {
	v.runs.netOnce.Do(func() {
		if n := v.cfg.RunNetwork; n != "" {
			v.runs.network = n
			return
		}
		if _, err := os.Stat("/.dockerenv"); err != nil {
			return
		}
		host, _ := os.Hostname()
		out, err := exec.Command("docker", "inspect", "-f",
			"{{range $k, $v := .NetworkSettings.Networks}}{{$k}}\n{{end}}", host).Output()
		if err != nil {
			return
		}
		for _, n := range strings.Fields(string(out)) {
			if n != "host" && n != "none" {
				v.runs.network = n
				return
			}
		}
	})
	return v.runs.network
}

// ---------- helper docker ----------

// stackFor mencari stack yang sesuai dengan folder Dockerfile.
func stackFor(a *analyzer.Analysis, dockerfile string) analyzer.Stack {
	if a == nil {
		return analyzer.Stack{}
	}
	dir := path.Dir(dockerfile)
	if dir == "." {
		dir = ""
	}
	for _, c := range a.Components {
		if c.AppDir == dir {
			return c
		}
	}
	return a.Stack
}

// primaryDockerfile memilih Dockerfile yang akan dijalankan: root jika ada.
func primaryDockerfile(dfs []string) string {
	for _, d := range dfs {
		if d == "Dockerfile" {
			return d
		}
	}
	if len(dfs) > 0 {
		return dfs[0]
	}
	return ""
}

// pickPort memilih port TCP dari JSON ExposedPorts; port dari analisis diutamakan.
func pickPort(exposedJSON string, prefer int) string {
	var m map[string]any
	json.Unmarshal([]byte(strings.TrimSpace(exposedJSON)), &m)
	var ports []int
	for k := range m {
		p, proto, _ := strings.Cut(k, "/")
		if proto != "" && proto != "tcp" {
			continue
		}
		if n, err := strconv.Atoi(p); err == nil {
			ports = append(ports, n)
		}
	}
	if len(ports) == 0 {
		return ""
	}
	sort.Ints(ports)
	for _, p := range ports {
		if p == prefer {
			return strconv.Itoa(p)
		}
	}
	return strconv.Itoa(ports[0])
}

// publishedPort membaca port host hasil `-p 127.0.0.1::PORT`.
func publishedPort(name, port string) string {
	out, err := exec.Command("docker", "port", name, port+"/tcp").Output()
	if err != nil {
		return ""
	}
	return parseHostPort(string(out))
}

func parseHostPort(out string) string {
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		l = strings.TrimSpace(l)
		if i := strings.LastIndex(l, ":"); i >= 0 && i < len(l)-1 {
			return l[i+1:]
		}
	}
	return ""
}

func containerIP(name, network string) string {
	out, err := exec.Command("docker", "inspect", "-f",
		fmt.Sprintf("{{with index .NetworkSettings.Networks %q}}{{.IPAddress}}{{end}}", network), name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func containerState(name string) (string, int) {
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", name).Output()
	if err != nil {
		return "", 0
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return "", 0
	}
	code, _ := strconv.Atoi(f[1])
	return f[0], code
}

func containerLogs(name string, n int) string {
	out, _ := exec.Command("docker", "logs", "--tail", strconv.Itoa(n), name).CombinedOutput()
	return strings.TrimSpace(string(out))
}

var (
	// Alamat lokal berbentuk URL dihitung sebagai baris listen dalam bahasa apa pun
	// ("Server berjalan pada http://localhost:5000").
	listenLineRe = regexp.MustCompile(`(?i)listen|serving|running on|started on|server (?:is )?(?:up|running|started)|bound to|on port|https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::\])`)
	allIfaceRe   = regexp.MustCompile(`(?i)0\.0\.0\.0:\d|\[::\]:\d|\bNetwork:\s|bound on host 0\.0\.0\.0`)
	portInLineRe = regexp.MustCompile(`(?i)(?:port\s*[:=]?\s*|(localhost|127\.0\.0\.1|0\.0\.0\.0|\[::\]|\]|\s|^|//)?:)(\d{2,5})\b`)
)

// portHint membaca log aplikasi untuk menebak kenapa uji HTTP gagal: aplikasi listen
// di port lain dari yang di-EXPOSE, atau hanya listen di localhost.
func portHint(logs, expected string) string {
	for _, line := range strings.Split(logs, "\n") {
		if !listenLineRe.MatchString(line) {
			continue
		}
		for _, m := range portInLineRe.FindAllStringSubmatch(line, -1) {
			p := m[2]
			if n, _ := strconv.Atoi(p); n < 80 || n > 65535 {
				continue
			}
			local := m[1] == "localhost" || m[1] == "127.0.0.1"
			if p != expected {
				hint := fmt.Sprintf("Log aplikasi menunjukkan aplikasi listen di port %s, sedangkan yang di-EXPOSE dan diuji adalah port %s. Samakan EXPOSE (dan env PORT) dengan port aplikasi.", p, expected)
				if local {
					hint += " Selain itu " + localHint(m[1]+":"+p)
				}
				return hint
			}
			if local {
				return "Aplikasi " + localHint(m[1]+":"+p)
			}
			return ""
		}
	}
	return ""
}

func localHint(addr string) string {
	return fmt.Sprintf("hanya listen di %s, sehingga tidak bisa diakses dari luar container. Ubah host-nya menjadi 0.0.0.0 (jika host tertulis langsung di kode, env HOST tidak berpengaruh: ubah baris kodenya saat build).", addr)
}

// localOnlyListen mengembalikan alamat "localhost:PORT" jika log menunjukkan server hanya
// listen di loopback container. Dipakai untuk menghentikan uji lebih awal.
func localOnlyListen(logs string) string {
	// Dev server seperti Vite/Next menampilkan "Local: http://localhost:…" sekaligus alamat jaringan.
	if allIfaceRe.MatchString(logs) {
		return ""
	}
	for _, line := range strings.Split(logs, "\n") {
		if !listenLineRe.MatchString(line) {
			continue
		}
		for _, m := range portInLineRe.FindAllStringSubmatch(line, -1) {
			if n, _ := strconv.Atoi(m[2]); n < 80 || n > 65535 {
				continue
			}
			if m[1] == "localhost" || m[1] == "127.0.0.1" {
				return m[1] + ":" + m[2]
			}
			break
		}
	}
	return ""
}

func tailLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func streamLogs(ctx context.Context, name string, onLine func(string)) {
	cmd := exec.CommandContext(ctx, "docker", "logs", "-f", name)
	pr, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return
	}
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		onLine(sc.Text())
	}
	cmd.Wait()
}

func removeImage(tag string) {
	if tag != "" {
		exec.Command("docker", "image", "rm", "-f", tag).Run()
	}
}
