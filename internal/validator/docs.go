package validator

// Dokumentasi otomatis: setelah build lolos dan aplikasi terbukti berjalan, RepoContainer
// menulis DOCKER.md berisi cara menjalankan, service, env, migrasi, dan hasil validasi.
// Semua isinya berasal dari file hasil generate dan hasil uji nyata (bukan tebakan AI),
// dan tidak pernah memuat nilai secret.

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/generator"
)

// DocsFile adalah nama file dokumentasi yang dibuat.
const DocsFile = "DOCKER.md"

// docsMarker menandai file dokumentasi buatan RepoContainer (dibuang sebelum validasi ulang).
const docsMarker = "<!-- dibuat otomatis oleh RepoContainer -->"

// IsGeneratedDocs: file ini dokumentasi buatan RepoContainer.
func IsGeneratedDocs(f generator.File) bool {
	return f.Path == DocsFile && strings.HasPrefix(f.Content, docsMarker)
}

// attemptNote mencatat masalah satu percobaan dan perbaikan AI-nya.
type attemptNote struct {
	Attempt int
	Problem string
	Fix     string
}

type docsInput struct {
	Analysis    *analyzer.Analysis
	Files       []generator.File
	Builds      []BuildResult // hasil build percobaan terakhir
	Attempts    int
	MaxAttempts int
	Run         *RunResult // nil jika uji jalan tidak dilakukan
	History     []attemptNote
	Env         map[string]string // gabungan .env.example dst. (nilai hanya ditampilkan untuk non-secret)
	Now         time.Time
}

type docService struct {
	Name, Source, Ports, Test string
	Build                     bool
}

var (
	composePortRe  = regexp.MustCompile(`^\s*-\s*["']?(?:\d+\.\d+\.\d+\.\d+:)?(?:(\d*):)?(\d+)(?:/\w+)?["']?\s*$`)
	composeImageRe = regexp.MustCompile(`(?m)^\s*image:\s*["']?([^"'\s]+)`)
	topVolumesRe   = regexp.MustCompile(`(?m)^volumes:\s*$`)
	credentialRe   = regexp.MustCompile(`(://[^:/@\s]+:)[^@\s]+@`)
	migrateRe      = regexp.MustCompile(`(?i)(php artisan migrate[^"'\n&;]*|(?:npx |bunx |pnpm |yarn )?prisma migrate deploy[^"'\n&;]*|prisma db push[^"'\n&;]*|alembic upgrade head|python[0-9.]* (?:\S+/)?manage\.py migrate[^"'\n&;]*|(?:bundle exec )?rails db:(?:migrate|prepare)|typeorm migration:run[^"'\n&;]*|sequelize(?:-cli)? db:migrate|knex migrate:latest|goose [^"'\n&;]*up|flyway migrate|liquibase update)`)
)

// buildDocs menyusun isi DOCKER.md.
func buildDocs(in docsInput) generator.File {
	a := in.Analysis
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	compose := composeFile(in.Files)
	services := docServices(in, compose)
	main := in.Analysis.Stack

	// ---- Judul & status ----
	w("%s\n# %s — Panduan Docker\n\n", docsMarker, a.Repo.Name)
	w("Dokumen ini dibuat otomatis oleh **RepoContainer** pada %s untuk repositori\n", tanggal(in.Now))
	w("[%s](%s) (branch `%s`).\n\n", a.Repo.FullName, a.Repo.URL, a.Repo.Branch)
	w("> **Status terverifikasi:** %s.\n\n", verifiedLine(in))

	// ---- Ringkasan ----
	w("## Ringkasan\n\n| | |\n|---|---|\n")
	if len(a.Components) < 2 { // monorepo: tiap komponen punya barisnya sendiri
		w("| Stack | %s |\n", stackLine(main))
	}
	for _, c := range a.Components {
		w("| Komponen `%s` | %s |\n", defaultStr(c.AppDir, "."), stackLine(c))
	}
	if backing := backingNames(services); len(backing) > 0 {
		w("| Layanan pendukung | %s |\n", strings.Join(backing, ", "))
	}
	if u := appURL(services, in.Run, compose != nil); u != "" {
		w("| Alamat aplikasi | %s |\n", u)
	}
	w("\n")

	// ---- File ----
	w("## File yang dihasilkan\n\nSalin file berikut ke repositori dengan path yang sama.\n\n| File | Fungsi |\n|---|---|\n")
	for _, f := range in.Files {
		if f.Path == DocsFile {
			continue
		}
		role := fileRole(f)
		if svc, ok := initScripts(compose)[f.Path]; ok {
			role = "skrip inisialisasi database `" + svc + "` (dijalankan sekali, saat volume datanya masih kosong)"
		}
		w("| `%s` | %s |\n", f.Path, role)
	}
	w("| `%s` | dokumen ini |\n\n", DocsFile)

	// ---- Cara menjalankan ----
	w("## Cara menjalankan\n\nPrasyarat: Docker Desktop / Docker Engine 24+ dengan Docker Compose v2.\n\n")
	step := 1
	switch {
	case len(in.Env) > 0:
		src := envExampleName(in.Files)
		w("%d. Siapkan file env lalu isi nilai rahasianya (lihat [Variabel lingkungan](#variabel-lingkungan)):\n   ```bash\n   cp %s .env\n   ```\n", step, src)
		step++
	case compose != nil && envRefRe.MatchString(compose.Content):
		w("%d. Buat file `.env` di root berisi variabel yang dirujuk `docker-compose.yml` sebagai `${...}` (lihat [Variabel lingkungan](#variabel-lingkungan)).\n", step)
		step++
	}
	if compose != nil {
		w("%d. Build dan jalankan seluruh stack:\n   ```bash\n   docker compose up --build -d\n   ```\n", step)
		step++
		if u := appURL(services, in.Run, true); u != "" {
			w("%d. Buka %s\n", step, u)
			step++
		}
		w("%d. Lihat log: `docker compose logs -f`. Hentikan: `docker compose down` (tambahkan `-v` untuk menghapus data database).\n\n", step)
	} else {
		df := "Dockerfile"
		ctx := "."
		if len(in.Builds) > 0 {
			df, ctx = in.Builds[0].Dockerfile, in.Builds[0].Context
		}
		port := portOf(in.Run, main)
		tag := strings.ToLower(a.Repo.Name)
		w("%d. Build image:\n   ```bash\n   docker build -t %s -f %s %s\n   ```\n", step, tag, df, ctx)
		step++
		envFlag := ""
		if len(in.Env) > 0 {
			envFlag = " --env-file .env"
		}
		w("%d. Jalankan:\n   ```bash\n   docker run --rm -p %s:%s%s %s\n   ```\n", step, port, port, envFlag, tag)
		step++
		w("%d. Buka http://localhost:%s%s\n\n", step, port, runPath(in.Run))
	}

	// ---- Service ----
	if len(services) > 0 {
		w("## Service\n\n| Service | Sumber | Port (host → container) | Hasil uji |\n|---|---|---|---|\n")
		for _, s := range services {
			w("| `%s` | %s | %s | %s |\n", s.Name, s.Source, defaultStr(s.Ports, "–"), defaultStr(s.Test, "–"))
		}
		w("\n")
	}

	// ---- Env ----
	if vars := envDocs(in, compose); len(vars) > 0 {
		w("## Variabel lingkungan\n\nNilai rahasia tidak dicantumkan. Isi sendiri di `.env` (jangan di-commit).\n\n")
		w("| Variabel | Wajib | Keterangan |\n|---|---|---|\n")
		for _, v := range vars {
			w("| `%s` | %s | %s |\n", v[0], v[1], v[2])
		}
		w("\n")
	}

	// ---- Database ----
	if db := databaseSection(in, compose, services); db != "" {
		w("## Database & migrasi\n\n%s\n", db)
	}

	// ---- Hasil validasi ----
	w("## Hasil validasi RepoContainer\n\n")
	w("| Dockerfile | Build context | Waktu build | Ukuran image |\n|---|---|---|---|\n")
	for _, r := range in.Builds {
		w("| `%s` | `%s` | %.0f dtk | %s |\n", r.Dockerfile, r.Context, r.Seconds, defaultStr(r.ImageSize, "–"))
	}
	w("\nBuild lolos pada percobaan ke-%d dari maksimal %d.", in.Attempts, in.MaxAttempts)
	if r := in.Run; r != nil && r.OK {
		w(" Uji jalan (`%s`): halaman `/` membalas **HTTP %d** dalam %.1f detik setelah container start.", modeCmd(r), r.HTTPStatus, r.Seconds)
	}
	w("\n\n")
	if len(in.History) > 0 {
		w("### Riwayat perbaikan oleh AI\n\n")
		for _, h := range in.History {
			w("- **Percobaan %d** — %s\n", h.Attempt, oneLine(h.Problem, 300))
			if h.Fix != "" {
				w("  - Perbaikan: %s\n", oneLine(h.Fix, 600))
			}
		}
		w("\n")
	}

	// ---- Catatan ----
	var notes []string
	notes = append(notes, a.Warnings...)
	if in.Run != nil {
		for _, n := range in.Run.Notes {
			// Detail internal uji jalan sudah tercakup di bagian lain dokumen.
			if !strings.HasPrefix(n, "Env diambil") && !strings.HasPrefix(n, "Layanan pendukung ikut berjalan") {
				notes = append(notes, n)
			}
		}
	}
	if len(notes) > 0 {
		w("## Catatan\n\n")
		for _, n := range notes {
			w("- %s\n", n)
		}
		w("\n")
	}

	// ---- Troubleshooting ----
	w("## Troubleshooting\n\n")
	w("- **Port sudah dipakai** — ubah angka sebelah kiri pada `ports` (mis. `\"8081:%s\"`).\n", portOf(in.Run, main))
	if compose != nil {
		w("- **Container berhenti** — `docker compose ps` lalu `docker compose logs <service>`.\n")
		w("- **Mengubah env** — edit `.env`, lalu `docker compose up -d` (container dibuat ulang otomatis).\n")
		if len(backingNames(services)) > 0 {
			w("- **Mulai dari database kosong** — `docker compose down -v && docker compose up -d`.\n")
		}
	} else {
		w("- **Container berhenti** — `docker ps -a` lalu `docker logs <container>`.\n")
	}
	w("- **Build ulang tanpa cache** — `docker compose build --no-cache` / `docker build --no-cache …`.\n")

	return generator.File{Path: DocsFile, Content: b.String()}
}

var namaBulan = [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli",
	"Agustus", "September", "Oktober", "November", "Desember"}

// tanggal memformat waktu dalam bahasa Indonesia, mis. "13 Desember 2026 15:00 UTC".
func tanggal(t time.Time) string {
	return fmt.Sprintf("%d %s %d %s", t.Day(), namaBulan[t.Month()-1], t.Year(), t.Format("15:04 MST"))
}

func verifiedLine(in docsInput) string {
	s := fmt.Sprintf("semua image berhasil di-build (percobaan ke-%d)", in.Attempts)
	if r := in.Run; r != nil && r.OK {
		s += fmt.Sprintf(" dan aplikasi berjalan — halaman `/` membalas HTTP %d dalam %.1f detik lewat `%s`", r.HTTPStatus, r.Seconds, modeCmd(r))
	} else {
		s += "; aplikasi belum diuji jalan"
	}
	return s
}

func modeCmd(r *RunResult) string {
	if r.Mode == "compose" {
		return "docker compose up"
	}
	return "docker run"
}

func stackLine(s analyzer.Stack) string {
	parts := []string{strings.TrimSpace(titleCase(s.Runtime) + " " + s.Version)}
	if len(s.Frameworks) > 0 {
		parts = append(parts, strings.Join(s.Frameworks, ", "))
	}
	if s.PackageManager != "" {
		parts = append(parts, s.PackageManager)
	}
	if s.Port > 0 {
		parts = append(parts, fmt.Sprintf("port %d", s.Port))
	}
	return strings.Join(parts, " · ")
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// docServices menggabungkan service di compose dengan hasil uji jalan.
func docServices(in docsInput, compose *generator.File) []docService {
	if compose == nil {
		return nil
	}
	tested := map[string]ServiceResult{}
	if in.Run != nil {
		for _, s := range in.Run.Services {
			tested[s.Name] = s
		}
	}
	running := map[string]bool{}
	if in.Run != nil {
		for _, n := range in.Run.Notes {
			if strings.HasPrefix(n, "Layanan pendukung ikut berjalan: ") {
				list := strings.SplitN(strings.TrimPrefix(n, "Layanan pendukung ikut berjalan: "), ".", 2)[0]
				for _, x := range strings.Split(list, ",") {
					running[strings.TrimSpace(x)] = true
				}
			}
		}
	}
	var out []docService
	for _, s := range parseServices(compose.Content) {
		block := serviceBlock(compose.Content, s.Name)
		ds := docService{Name: s.Name, Build: s.Build, Ports: composePorts(block)}
		if s.Build {
			ds.Source = "build `" + s.Dockerfile + "`"
		} else if m := composeImageRe.FindStringSubmatch(block); m != nil {
			ds.Source = "image `" + m[1] + "`"
		} else {
			ds.Source = "–"
		}
		if t, ok := tested[s.Name]; ok {
			switch {
			case t.OK:
				ds.Test = fmt.Sprintf("✓ HTTP %d", t.HTTPStatus)
			case t.Error != "":
				ds.Test = "✗ " + oneLine(t.Error, 80)
			}
		} else if running[s.Name] {
			ds.Test = "✓ berjalan"
		}
		out = append(out, ds)
	}
	return out
}

// composePorts mengubah daftar ports di blok service menjadi "8080 → 80, …".
func composePorts(block string) string {
	var out []string
	in := false
	indent := -1
	for _, l := range strings.Split(block, "\n") {
		ind, k, _ := yamlLine(l)
		if k == "ports" {
			in, indent = true, ind
			continue
		}
		if in {
			if k != "" && ind <= indent {
				break
			}
			if m := composePortRe.FindStringSubmatch(l); m != nil {
				if m[1] == "" {
					out = append(out, "acak → "+m[2])
				} else {
					out = append(out, m[1]+" → "+m[2])
				}
			}
		}
	}
	return strings.Join(out, ", ")
}

func backingNames(svcs []docService) []string {
	var out []string
	for _, s := range svcs {
		if !s.Build {
			out = append(out, s.Name)
		}
	}
	return out
}

// appURL: alamat aplikasi utama di komputer pengguna setelah mengikuti panduan.
func appURL(svcs []docService, run *RunResult, compose bool) string {
	if !compose {
		return ""
	}
	primary := ""
	if run != nil && len(run.Services) > 0 {
		primary = run.Services[0].Name
	}
	for _, s := range svcs {
		if s.Build && (primary == "" || s.Name == primary) && s.Ports != "" {
			host := strings.SplitN(strings.SplitN(s.Ports, ",", 2)[0], " → ", 2)[0]
			if host != "acak" {
				return "http://localhost:" + host + runPath(run)
			}
		}
	}
	return ""
}

// runPath: path halaman aplikasi yang terbukti tampil saat uji jalan ("/" atau base path, mis. "/repo/").
func runPath(run *RunResult) string {
	if run == nil || run.URL == "" {
		return "/"
	}
	u, err := url.Parse(run.URL)
	if err != nil || u.Path == "" {
		return "/"
	}
	return u.Path
}

func portOf(run *RunResult, st analyzer.Stack) string {
	if run != nil && run.Port != "" {
		return run.Port
	}
	if st.Port > 0 {
		return fmt.Sprint(st.Port)
	}
	return "8080"
}

func envExampleName(files []generator.File) string {
	for _, f := range files {
		if strings.HasPrefix(path.Base(f.Path), ".env.") {
			return f.Path
		}
	}
	return ".env.example"
}

func fileRole(f generator.File) string {
	base := path.Base(f.Path)
	dir := path.Dir(f.Path)
	where := ""
	if dir != "." {
		where = " untuk `" + dir + "/`"
	}
	switch {
	case base == "Dockerfile" || strings.HasSuffix(base, ".Dockerfile"):
		return "resep image" + where
	case base == ".dockerignore":
		return "file yang dikecualikan dari build context" + where
	case strings.Contains(base, "compose"):
		return "menjalankan seluruh stack (aplikasi + layanan pendukung)"
	case strings.HasPrefix(base, ".env"):
		return "contoh variabel lingkungan"
	case strings.HasSuffix(base, ".sh"):
		if migrateRe.MatchString(f.Content) {
			return "skrip start container (migrasi database lalu server)"
		}
		return "skrip start container"
	case strings.HasSuffix(base, ".conf"):
		return "konfigurasi web server"
	}
	return "file pendukung"
}

// envDocs menyusun baris tabel env: nama, wajib, keterangan. Nilai secret tidak pernah ditampilkan.
func envDocs(in docsInput, compose *generator.File) [][3]string {
	names := map[string]bool{}
	for k := range in.Env {
		names[k] = true
	}
	required := map[string]bool{}
	referenced := map[string]bool{} // dipakai compose lewat ${VAR}
	fixed := map[string]string{}    // nilai yang sudah ditetapkan di "environment" service yang di-build
	if compose != nil {
		for _, s := range parseServices(compose.Content) {
			if !s.Build {
				continue
			}
			for k, v := range composeEnvironment(serviceBlock(compose.Content, s.Name)) {
				names[k] = true
				if _, seen := fixed[k]; !seen {
					fixed[k] = v
				}
			}
		}
		for _, m := range envRefRe.FindAllStringSubmatch(compose.Content, -1) {
			names[m[1]] = true
			referenced[m[1]] = true
		}
		for _, k := range requiredEnv(compose.Content) {
			required[k] = true
		}
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	const maxVars = 40
	var rows [][3]string
	for i, k := range keys {
		if i == maxVars {
			rows = append(rows, [3]string{"…", "", fmt.Sprintf("%d variabel lain, lihat file env contoh", len(keys)-maxVars)})
			break
		}
		req := "–"
		if required[k] {
			req = "ya"
		}
		v := strings.TrimSpace(in.Env[k])
		if strings.HasPrefix(v, demoPrefix) || v == demoValue {
			v = "" // nilai demo dari uji jalan, bukan nilai dari repositori
		}
		var desc string
		cv, inCompose := fixed[k]
		switch {
		case inCompose && strings.Contains(cv, "${"):
			desc = "diatur di `docker-compose.yml` dari nilai di `.env`"
			if secretKeyRe.MatchString(k) {
				desc += " (rahasia)"
			}
		case inCompose && secretKeyRe.MatchString(k):
			desc = "rahasia, diatur di `docker-compose.yml` — ganti nilainya sebelum dipakai di produksi"
		case inCompose:
			desc = "diatur di `docker-compose.yml`: `" + oneLine(credentialRe.ReplaceAllString(cv, "${1}***@"), 60) + "`"
		case secretKeyRe.MatchString(k):
			desc = "rahasia — isi nilai acak yang kuat"
			if v == "" && !required[k] && !referenced[k] {
				desc = "rahasia — opsional, kosongkan bila tidak dipakai"
			}
		case v == "":
			desc = "isi sesuai kebutuhan"
		default:
			desc = "contoh: `" + oneLine(credentialRe.ReplaceAllString(v, "${1}***@"), 60) + "`"
		}
		rows = append(rows, [3]string{k, req, desc})
	}
	return rows
}

// composeEnvironment membaca "environment" satu blok service, bentuk map (KEY: v)
// maupun daftar (- KEY=v).
func composeEnvironment(block string) map[string]string {
	out := map[string]string{}
	in, indent := false, -1
	for _, l := range strings.Split(block, "\n") {
		ind, k, v := yamlLine(l)
		if k == "" && v == "" {
			continue
		}
		if k == "environment" {
			in, indent = true, ind
			continue
		}
		if !in {
			continue
		}
		if ind <= indent {
			break
		}
		if k != "" {
			out[k] = v
		} else if key, val, ok := strings.Cut(strings.Trim(v, `"'`), "="); ok {
			out[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	return out
}

func databaseSection(in docsInput, compose *generator.File, svcs []docService) string {
	var b strings.Builder
	var cmds []string
	for _, f := range in.Files {
		for _, m := range migrateRe.FindAllString(f.Content, -1) {
			m = strings.TrimSpace(m)
			if !containsStr(cmds, m) {
				cmds = append(cmds, m)
			}
		}
	}
	backing := backingNames(svcs)
	inits := initScripts(compose)
	if len(cmds) == 0 && len(backing) == 0 && len(inits) == 0 {
		return ""
	}
	if len(backing) > 0 {
		fmt.Fprintf(&b, "- Layanan pendukung dijalankan oleh compose: %s.\n", strings.Join(backing, ", "))
	}
	if len(inits) > 0 {
		var names []string
		for p := range inits {
			names = append(names, p)
		}
		sort.Strings(names)
		fmt.Fprintf(&b, "- Skrip inisialisasi `%s` dijalankan otomatis oleh image database hanya saat volume datanya masih kosong "+
			"(start pertama). Setelah mengubah skrip itu, jalankan `docker compose down -v` agar dijalankan ulang (data ikut terhapus).\n",
			strings.Join(names, "`, `"))
	}
	switch {
	case len(cmds) > 0:
		fmt.Fprintf(&b, "- Migrasi dijalankan otomatis saat container start: `%s`.\n", strings.Join(cmds, "`, `"))
	case len(inits) == 0:
		b.WriteString("- Database dimulai kosong dan migrasi tidak dijalankan otomatis; jalankan perintah migrasi aplikasi bila diperlukan.\n")
	}
	if compose != nil && topVolumesRe.MatchString(compose.Content) {
		b.WriteString("- Data disimpan di named volume, jadi tetap ada saat container dibuat ulang. `docker compose down -v` menghapusnya.\n")
	}
	return b.String()
}

// initScripts: file repositori yang di-mount ke /docker-entrypoint-initdb.d sebuah service
// (postgres, mysql, mongo menjalankannya sekali saat inisialisasi). path → nama service.
func initScripts(compose *generator.File) map[string]string {
	out := map[string]string{}
	if compose == nil {
		return out
	}
	base := path.Dir(compose.Path)
	for _, s := range parseServices(compose.Content) {
		for _, v := range serviceVolumes(serviceBlock(compose.Content, s.Name)) {
			if v.relative() && strings.Contains(v.dst, "docker-entrypoint-initdb.d") {
				out[path.Clean(path.Join(base, v.src))] = s.Name
			}
		}
	}
	return out
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

func defaultStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
