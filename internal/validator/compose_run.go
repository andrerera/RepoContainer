package validator

// Uji jalan mode compose: dipakai jika docker-compose.yml hasil generate punya layanan
// pendukung (database/redis) atau lebih dari satu service yang di-build. Stack dijalankan
// dengan `docker compose up` memakai image yang SUDAH divalidasi (tanpa build ulang),
// ditambah file override yang:
//   - mengganti semua port ke 127.0.0.1:<acak> (tidak bentrok, tidak terbuka ke jaringan),
//   - menghapus container_name/restart agar beberapa demo bisa berjalan bersamaan,
//   - membatasi resource service aplikasi, dan
//   - mencabut mount docker.sock bila ada.
// Env diambil dari .env/.env.example repositori; variabel wajib yang kosong diisi nilai demo.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/generator"
)

type composePlan struct {
	file     string // path file compose (relatif root repo)
	content  string
	services []composeService
}

// uses: apakah Dockerfile ini dipakai service compose (image-nya perlu disimpan).
func (p *composePlan) uses(df string) bool {
	if p == nil {
		return false
	}
	for _, s := range p.services {
		if s.Build && s.Dockerfile == df {
			return true
		}
	}
	return false
}

// planCompose memutuskan apakah uji jalan memakai docker compose.
func planCompose(files []generator.File, dockerfiles []string) *composePlan {
	cf := composeFile(files)
	if cf == nil {
		return nil
	}
	svcs := parseServices(cf.Content)
	built := 0
	for _, s := range svcs {
		if s.Build {
			if !containsStr(dockerfiles, s.Dockerfile) {
				return nil // compose merujuk Dockerfile yang tidak ikut divalidasi
			}
			built++
		}
	}
	// Compose dipakai juga untuk satu service: environment/command/env_file di compose
	// adalah bagian dari konfigurasi yang dihasilkan dan harus ikut diuji.
	if built == 0 {
		return nil
	}
	return &composePlan{file: cf.Path, content: cf.Content, services: svcs}
}

func (v *Validator) runCompose(ctx context.Context, src string, plan *composePlan, kept map[string]BuildResult,
	primaryDF string, a *analyzer.Analysis, emit func(Event)) RunResult {

	project := "rc-run-" + randomID()
	res := RunResult{Dockerfile: primaryDF, Mode: "compose", Container: project}
	var images []string
	for _, b := range kept {
		images = append(images, b.image)
	}
	// File yang di-bind-mount ke service pendukung (mis. skrip init database) dipanggang ke image.
	baked, bakedImages := v.bakeMounts(ctx, src, project, plan, emit)
	images = append(images, bakedImages...)
	// Daftarkan sejak awal agar setiap jalur gagal membersihkan project + image lewat StopRun.
	v.makeRoom()
	v.track(&runInfo{name: project, compose: true, images: images, started: time.Now()})
	fail := func(msg string) RunResult {
		v.StopRun(project)
		res.Error, res.Container = msg, ""
		return res
	}

	// 1. Port tiap service yang di-build: dari EXPOSE image yang sudah divalidasi.
	ports := map[string]string{}
	var built, backing []string
	for _, s := range plan.services {
		if !s.Build {
			backing = append(backing, s.Name)
			continue
		}
		built = append(built, s.Name)
		st := stackFor(a, s.Dockerfile)
		if p := pickPort(kept[s.Dockerfile].exposed, st.Port); p != "" {
			ports[s.Name] = p
		}
	}

	// 2. Env: .env di root dibaca compose otomatis; variabel wajib yang kosong diisi lewat env proses.
	dotenv := loadEnvFile(filepath.Join(src, ".env"))
	merged := collectEnv(src)
	required := requiredEnv(plan.content)
	// fills dikirim lewat env proses compose (prioritasnya di atas file .env), jadi hanya
	// berisi variabel wajib yang TIDAK punya nilai di .env.
	fills := map[string]string{}
	var missing []string
	for _, k := range required {
		switch {
		case strings.TrimSpace(dotenv[k]) != "":
			// sudah ada di .env
		case strings.TrimSpace(merged[k]) != "":
			fills[k] = merged[k] // ada di .env.example
		default:
			missing = append(missing, k)
		}
	}
	tmp := map[string]string{}
	filledNames := fillEnv(tmp, missing)
	// Secret di .env/.env.example yang masih placeholder (mis. SECRET_KEY=changethis) sering
	// sengaja ditolak aplikasi; timpa lewat env proses dengan nilai demo acak.
	for _, envs := range []map[string]string{dotenv, merged} {
		for k, val := range envs {
			if _, done := tmp[k]; done {
				continue
			}
			switch {
			case strings.HasPrefix(val, demoPrefix):
				// Sudah diisi pada percobaan sebelumnya (file .env sementara sudah di-patch).
				tmp[k] = val
				filledNames = append(filledNames, k)
			case needsDemoSecret(k, val):
				tmp[k] = demoSecret()
				filledNames = append(filledNames, k)
			}
		}
	}
	sort.Strings(filledNames)
	for k, val := range tmp {
		fills[k] = val
	}
	// Di dalam compose, "localhost" adalah container itu sendiri. Alamat database/cache di env
	// repositori (mis. DATABASE_URL=...@localhost:5432) diarahkan ke service compose-nya.
	hosts := backingHosts(plan.content)
	final := map[string]string{} // nilai yang akhirnya dilihat container: example < .env < fills
	for _, envs := range []map[string]string{merged, dotenv, fills} {
		for k, val := range envs {
			final[k] = val
		}
	}
	var redirected []string
	for k, val := range final {
		if nv, svc := redirectLocalhost(k, val, hosts); svc != "" {
			fills[k] = nv
			redirected = append(redirected, k+" → "+svc)
		}
	}
	sort.Strings(redirected)
	if len(redirected) > 0 {
		res.Notes = append(res.Notes, "Di dalam compose, localhost adalah container itu sendiri: alamat localhost di .env "+
			"harus diganti dengan nama service-nya ("+strings.Join(redirected, ", ")+"). Saat uji jalan, RepoContainer menggantinya otomatis.")
	}
	// Samakan nilai demo di file .env (salinan sementara) agar service yang membaca env_file
	// dan service yang memakai ${VAR} melihat nilai yang sama.
	patchEnvFile(filepath.Join(src, ".env"), fills)
	// env_file yang dirujuk compose: yang ada di-patch, yang tidak ada dibuat dari gabungan env contoh.
	for _, ef := range envFilesOf(plan.content) {
		p := filepath.Join(src, filepath.FromSlash(path.Clean(ef)))
		if !strings.HasPrefix(p, src) {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			patchEnvFile(p, fills)
		} else if os.IsNotExist(err) {
			env := collectEnv(src, path.Dir(ef))
			for k, val := range fills {
				env[k] = val
			}
			os.MkdirAll(filepath.Dir(p), 0o755)
			writeEnvFile(p, env)
		}
	}
	nEnv := len(merged)
	if nEnv == 0 {
		nEnv = len(dotenv)
	}
	if nEnv > 0 || len(filledNames) > 0 {
		res.Notes = append(res.Notes, envNote(nEnv, filledNames))
	}

	// Service yang di-build tanpa env_file sendiri menerima env repositori (.env.example dst.
	// dari root + folder build context) seperti pada mode docker run; "environment" di
	// compose tetap menang.
	appEnv := map[string]string{}
	for i, s := range plan.services {
		if !s.Build || serviceHasEnvFile(plan.content, s.Name) {
			continue
		}
		env := collectEnv(src, s.Context)
		if len(env) == 0 {
			continue
		}
		for k, val := range fills {
			env[k] = val
		}
		name := fmt.Sprintf(".rc-run.svc%d.env", i)
		if err := writeEnvFile(filepath.Join(src, name), env); err == nil {
			appEnv[s.Name] = name
		}
	}

	// 3. Alamat localhost:PORT yang di-hardcode di frontend: service pemilik port itu dipasang
	//    di port host yang sama (jika kosong), bukan port acak.
	fixedPorts := map[string]string{}
	var pinNotes []string
	if refs := findLocalRefs(src); len(refs) > 0 {
		var targets []pinTarget
		for _, name := range orderServices(plan, primaryDF, built) {
			targets = append(targets, pinTarget{Name: name, ContainerPort: ports[name],
				HostPorts: composeHostPorts(serviceBlock(plan.content, name))})
		}
		fixedPorts, pinNotes = v.choosePins(planPortPins(refs, targets), func(s string) string { return "service " + s })
	}

	// 4. File override.
	overridePath := filepath.Join(src, ".rc-run.override.yml")
	writeOverride := func() error {
		return os.WriteFile(overridePath, []byte(composeOverrideFixed(plan, kept, ports, fixedPorts, appEnv, baked)), 0o644)
	}
	if err := writeOverride(); err != nil {
		return fail("Gagal menulis override compose: " + err.Error())
	}

	desc := strings.Join(built, ", ")
	if len(backing) > 0 {
		desc += " + " + strings.Join(backing, ", ")
	}
	emit(Event{Type: "status", Message: "Menjalankan stack dengan docker compose…",
		Detail: desc + " · image hasil validasi dipakai langsung (tanpa build ulang)"})
	args := []string{"compose", "-p", project, "--project-directory", src,
		"-f", filepath.Join(src, filepath.FromSlash(plan.file)), "-f", overridePath,
		"up", "-d", "--no-build"}
	args = append(args, built...)
	upCtx, cancel := context.WithTimeout(ctx, v.cfg.BuildTimeout)
	defer cancel()
	composeUp := func() (*exec.Cmd, string) {
		cmd := exec.CommandContext(upCtx, "docker", args...)
		cmd.Dir = src
		cmd.Env = cleanCmdEnv(fills) // tanpa rahasia RepoContainer
		out := runStreaming(cmd, func(l string) { emit(Event{Type: "log", Line: "[compose] " + l}) })
		return cmd, out
	}
	cmd, out := composeUp()
	if len(fixedPorts) > 0 && upCtx.Err() == nil && (cmd.ProcessState == nil || !cmd.ProcessState.Success()) && portBindError(out) {
		// Port tetap dipakai program di luar Docker: ulang dengan port acak. compose up membuat
		// ulang container yang konfigurasinya berubah; service lain yang sudah jalan dibiarkan.
		for svc, p := range fixedPorts {
			pinNotes = replacePinNote(pinNotes, p)
			delete(fixedPorts, svc)
		}
		emit(Event{Type: "log", Line: "[compose] port tetap sedang dipakai program lain; dicoba ulang dengan port acak"})
		if err := writeOverride(); err != nil {
			return fail("Gagal menulis override compose: " + err.Error())
		}
		cmd, out = composeUp()
	}
	res.Notes = append(res.Notes, pinNotes...)
	if upCtx.Err() == context.DeadlineExceeded {
		return fail(fmt.Sprintf("docker compose up melebihi batas waktu %s.", v.cfg.BuildTimeout))
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Success() {
		// Log container yang mati (mis. database yang gagal start) adalah petunjuk utamanya.
		res.Logs = exitedLogs(project)
		return fail("docker compose up gagal: " + composeError(out))
	}

	// 5. Sambungkan RepoContainer ke jaringan project agar service bisa diuji langsung.
	self := selfContainer()

	// 6. Uji HTTP setiap service yang di-build (service utama lebih dulu).
	order := orderServices(plan, primaryDF, built)
	start := time.Now()
	for _, name := range order {
		sr := ServiceResult{Name: name, Dockerfile: dockerfileOf(plan, name), Port: ports[name]}
		id := composeContainer(project, name)
		switch {
		case id == "":
			sr.Error = "Container service tidak ditemukan."
		case sr.Port == "":
			sr.Error = "Image tidak punya EXPOSE; uji HTTP dilewati."
		default:
			network := ""
			if self != "" {
				network = firstNetwork(id)
				if network != "" {
					exec.Command("docker", "network", "connect", network, self).Run()
					v.addNetwork(project, network)
				}
			}
			pr := v.probe(ctx, id, sr.Port, network, name, hintsFor(stackFor(a, sr.Dockerfile)), emit)
			if pr.hostPort != "" {
				sr.URL = v.publicURL(pr.hostPort) + strings.TrimPrefix(pr.path, "/")
			}
			if sr.Dockerfile == primaryDF && pr.err == nil {
				res.AssetError, res.Redirect, res.Endpoint = pr.assetErr, pr.redirect, pr.endpoint
				res.Notes = append(res.Notes, probeNotes(pr)...)
			}
			if pr.err != nil {
				sr.Error = pr.err.Error()
				if sr.Dockerfile == primaryDF {
					res.Logs = pr.logs
				}
			} else {
				sr.OK, sr.HTTPStatus = true, pr.status
				if sr.Dockerfile == primaryDF && pr.logs != "" {
					res.Logs = pr.logs // HTTP 5xx: body respons + log
				}
			}
		}
		res.Services = append(res.Services, sr)
		if ctx.Err() != nil {
			return fail(ctx.Err().Error())
		}
	}
	res.Seconds = time.Since(start).Seconds()

	main := res.Services[0]
	res.Port, res.URL, res.HTTPStatus = main.Port, main.URL, main.HTTPStatus
	res.OK = main.OK
	if !main.OK {
		res.Error = fmt.Sprintf("Service %s gagal: %s", main.Name, main.Error)
		if res.Logs == "" {
			res.Logs = containerLogs(composeContainer(project, main.Name), 40)
		}
		v.StopRun(project)
		res.Container = ""
		res.Services = markStopped(res.Services)
		return res
	}
	// Hanya layanan pendukung yang benar-benar dinyalakan (dependency service yang di-build).
	backing = runningBacking(project, built)
	if len(backing) > 0 {
		res.Notes = append(res.Notes, "Layanan pendukung ikut berjalan: "+strings.Join(backing, ", ")+
			". Database dimulai kosong; migrasi hanya berjalan jika compose/entrypoint menjalankannya.")
	}
	res.ExpiresAt = v.scheduleStop(project)
	return res
}

// runningBacking: service project yang sedang berjalan selain service yang di-build.
func runningBacking(project string, built []string) []string {
	out, err := exec.Command("docker", "ps", "--filter", "label=com.docker.compose.project="+project,
		"--format", `{{.Label "com.docker.compose.service"}}`).Output()
	if err != nil {
		return nil
	}
	var svcs []string
	for _, s := range strings.Fields(string(out)) {
		if !containsStr(built, s) && !containsStr(svcs, s) {
			svcs = append(svcs, s)
		}
	}
	sort.Strings(svcs)
	return svcs
}

// exitedLogs mengumpulkan log terakhir dari container project yang sudah berhenti.
func exitedLogs(project string) string {
	out, err := exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project,
		"--filter", "status=exited", "--format", `{{.Label "com.docker.compose.service"}} {{.ID}}`).Output()
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		svc, id, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "--- service %s (berhenti) ---\n%s\n", svc, tailLines(containerLogs(id, 200), 25))
	}
	// Service yang hidup tetapi healthcheck-nya gagal membuat "depends_on: service_healthy"
	// tidak pernah terpenuhi. Penyebabnya ada di output healthcheck, bukan di log container.
	out, err = exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project,
		"--filter", "health=unhealthy", "--format", `{{.Label "com.docker.compose.service"}} {{.ID}}`).Output()
	if err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			svc, id, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			fmt.Fprintf(&b, "--- service %s (berjalan tetapi UNHEALTHY: healthcheck gagal) ---\n%s\nLog container:\n%s\n",
				svc, healthOutput(id), tailLines(containerLogs(id, 200), 10))
		}
	}
	return strings.TrimSpace(b.String())
}

// healthOutput mengembalikan perintah healthcheck dan output percobaan terakhirnya.
func healthOutput(id string) string {
	out, err := exec.Command("docker", "inspect", "--format",
		`{{json .Config.Healthcheck.Test}}{{"\n"}}{{range .State.Health.Log}}exit={{.ExitCode}} {{.Output}}{{"\n"}}{{end}}`, id).Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) == 0 {
		return ""
	}
	test := "Healthcheck: " + lines[0]
	var last []string
	for _, l := range lines[1:] {
		if l = strings.TrimSpace(l); l != "" {
			last = append(last, l)
		}
	}
	if len(last) > 2 {
		last = last[len(last)-2:]
	}
	return test + "\nOutput healthcheck terakhir:\n" + oneLineEach(last, 400)
}

func oneLineEach(ls []string, max int) string {
	for i, l := range ls {
		l = strings.Join(strings.Fields(l), " ")
		if len(l) > max {
			l = l[:max] + "…"
		}
		ls[i] = l
	}
	return strings.Join(ls, "\n")
}

func markStopped(svcs []ServiceResult) []ServiceResult {
	for i := range svcs {
		svcs[i].URL = ""
	}
	return svcs
}

// composeOverride membuat file override untuk demo.
// composeOverride membuat file override untuk uji jalan. appEnv: service → file env
// (relatif project directory) yang disuntikkan sebagai env_file; prioritasnya di bawah
// "environment" milik compose.
func composeOverride(plan *composePlan, kept map[string]BuildResult, ports, appEnv map[string]string, baked map[string]bakedSvc) string {
	return composeOverrideFixed(plan, kept, ports, nil, appEnv, baked)
}

// composeOverrideFixed: seperti composeOverride, tetapi service di fixed dipasang di port host
// tetap (alamat localhost:PORT di-hardcode di frontend), bukan port acak.
func composeOverrideFixed(plan *composePlan, kept map[string]BuildResult, ports, fixed, appEnv map[string]string, baked map[string]bakedSvc) string {
	var b strings.Builder
	b.WriteString("# Dibuat otomatis oleh RepoContainer untuk uji jalan.\nservices:\n")
	for _, s := range plan.services {
		fmt.Fprintf(&b, "  %s:\n", yamlKey(s.Name))
		b.WriteString("    container_name: !reset null\n    restart: !reset null\n")
		if s.Build {
			fmt.Fprintf(&b, "    image: %s\n    build: !reset null\n    pull_policy: never\n", kept[s.Dockerfile].image)
			if f := appEnv[s.Name]; f != "" {
				fmt.Fprintf(&b, "    env_file:\n      - %s\n", strconv.Quote(f))
			}
			if p := ports[s.Name]; p != "" {
				fmt.Fprintf(&b, "    ports: !override\n      - \"127.0.0.1:%s:%s\"\n", fixed[s.Name], p)
			} else {
				b.WriteString("    ports: !reset []\n")
			}
			b.WriteString("    volumes: !reset []\n    mem_limit: 1g\n    cpus: 2\n    pids_limit: 512\n")
			b.WriteString("    security_opt: !override\n      - no-new-privileges:true\n")
		} else {
			b.WriteString("    ports: !reset []\n")
			if bk, ok := baked[s.Name]; ok {
				fmt.Fprintf(&b, "    image: %s\n    pull_policy: never\n", bk.image)
				if len(bk.keep) == 0 {
					b.WriteString("    volumes: !reset []\n")
				} else {
					b.WriteString("    volumes: !override\n")
					for _, k := range bk.keep {
						fmt.Fprintf(&b, "      - %s\n", strconv.Quote(k))
					}
				}
			} else if serviceMountsDockerSock(plan.content, s.Name) {
				b.WriteString("    volumes: !reset []\n")
			}
		}
	}
	return b.String()
}

var plainKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func yamlKey(k string) string {
	if plainKeyRe.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

// serviceBlock mengembalikan isi blok satu service (baris-baris di bawah "  name:").
// Hanya key yang menjadi anak langsung "services:" yang cocok, jadi "db:" di dalam
// depends_on milik service lain tidak ikut terhitung.
func serviceBlock(content, name string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	inServices, childIndent := false, -1
	in, indent := false, -1
	for _, l := range lines {
		ind, k, _ := yamlLine(l)
		if k == "" && strings.TrimSpace(l) == "" {
			continue
		}
		if in {
			if k != "" && ind <= indent {
				break
			}
			out = append(out, l)
			continue
		}
		if k != "" && ind == 0 {
			inServices, childIndent = k == "services", -1
			continue
		}
		if !inServices || k == "" {
			continue
		}
		if childIndent < 0 {
			childIndent = ind
		}
		if ind == childIndent && k == name {
			in, indent = true, ind
		}
	}
	return strings.Join(out, "\n")
}

// serviceMountsDockerSock memeriksa apakah blok service menyebut docker.sock.
func serviceMountsDockerSock(content, name string) bool {
	return strings.Contains(serviceBlock(content, name), "docker.sock")
}

// serviceHasEnvFile: service sudah punya env_file sendiri.
func serviceHasEnvFile(content, name string) bool {
	return envFileKeyRe.MatchString(serviceBlock(content, name))
}

var envFileKeyRe = regexp.MustCompile(`(?m)^\s*env_file:`)

var envFileLineRe = regexp.MustCompile(`^\s*env_file:\s*(\S*)`)
var listPathRe = regexp.MustCompile(`^\s*-\s*(?:path:\s*)?["']?([^"'\s]+)`)

// envFilesOf mengembalikan path env_file yang dirujuk compose (bentuk string atau daftar).
func envFilesOf(content string) []string {
	var out []string
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := envFileLineRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		if v := strings.Trim(m[1], `"'`); v != "" {
			out = append(out, v)
			continue
		}
		base := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
		for j := i + 1; j < len(lines); j++ {
			ind := len(lines[j]) - len(strings.TrimLeft(lines[j], " "))
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if ind <= base && !strings.HasPrefix(strings.TrimSpace(lines[j]), "-") {
				break
			}
			if pm := listPathRe.FindStringSubmatch(lines[j]); pm != nil {
				out = append(out, pm[1])
			}
		}
	}
	return out
}

func orderServices(plan *composePlan, primaryDF string, built []string) []string {
	var first string
	for _, s := range plan.services {
		if s.Build && s.Dockerfile == primaryDF {
			first = s.Name
		}
	}
	out := []string{}
	if first != "" {
		out = append(out, first)
	}
	for _, n := range built {
		if n != first {
			out = append(out, n)
		}
	}
	return out
}

func dockerfileOf(plan *composePlan, name string) string {
	for _, s := range plan.services {
		if s.Name == name {
			return s.Dockerfile
		}
	}
	return ""
}

func composeContainer(project, service string) string {
	out, err := exec.Command("docker", "ps", "-aq",
		"--filter", "label=com.docker.compose.project="+project,
		"--filter", "label=com.docker.compose.service="+service).Output()
	if err != nil {
		return ""
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

func firstNetwork(id string) string {
	out, err := exec.Command("docker", "inspect", "-f",
		"{{range $k, $v := .NetworkSettings.Networks}}{{$k}}\n{{end}}", id).Output()
	if err != nil {
		return ""
	}
	for _, n := range strings.Fields(string(out)) {
		if n != "host" && n != "none" {
			return n
		}
	}
	return ""
}

func (v *Validator) addNetwork(name, network string) {
	v.runs.mu.Lock()
	defer v.runs.mu.Unlock()
	if info, ok := v.runs.items[name]; ok && !containsStr(info.networks, network) {
		info.networks = append(info.networks, network)
	}
}

// runStreaming menjalankan perintah, men-stream setiap baris output, dan mengembalikan 60 baris terakhir.
func runStreaming(cmd *exec.Cmd, onLine func(string)) string {
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	tail := newRing(60)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			tail.add(sc.Text())
			onLine(sc.Text())
		}
		io.Copy(io.Discard, pr)
	}()
	if err := cmd.Start(); err == nil {
		cmd.Wait()
	} else {
		pw.CloseWithError(err)
		tail.add(err.Error())
	}
	pw.Close()
	<-done
	return tail.String()
}

// composeError memilih baris error yang paling informatif dari output compose.
func composeError(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if strings.Contains(strings.ToLower(l), "error") || strings.Contains(l, "required variable") || strings.Contains(l, "not set") {
			return l
		}
	}
	return lastLine(out)
}
