package analyzer

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Stack adalah kesimpulan tentang cara membangun & menjalankan aplikasi.
type Stack struct {
	Name           string   `json:"name"` // nama komponen/service (mis. backend, frontend, app)
	Runtime        string   `json:"runtime"` // node, python, go, java, php, ruby, rust, dotnet, static
	Version        string   `json:"version"`
	AppDir         string   `json:"appDir"` // "" = root repositori
	Frameworks     []string `json:"frameworks"`
	PackageManager string   `json:"packageManager"`
	BuildTool      string   `json:"buildTool"` // go, maven, gradle
	BuildCommand   string   `json:"buildCommand"`
	StartCommand   string   `json:"startCommand"`
	Entrypoint     string   `json:"entrypoint"` // file/paket utama (mis. ./cmd/api, app.main:app)
	Port           int      `json:"port"`
	StaticSite     bool     `json:"staticSite"`
	OutputDir      string   `json:"outputDir"`
	Services       []string `json:"services"` // postgres, mysql, mongodb, redis
	EnvFile        string   `json:"envFile"`
	ExtraPackages  []string `json:"extraPackages"` // paket tambahan yang perlu diinstal di image
	Info           map[string]string `json:"info"`
	Evidence       []string `json:"evidence"`
	Code           *CodeFacts `json:"code,omitempty"` // fakta dari kode sumber
}

var langsOfRuntime = map[string][]string{}

func init() {
	for l, rt := range runtimeOfLang {
		langsOfRuntime[rt] = append(langsOfRuntime[rt], l)
	}
}

func runtimeShare(a *Analysis, runtime string) float64 {
	var s float64
	for _, l := range a.Languages {
		for _, name := range langsOfRuntime[runtime] {
			if l.Name == name {
				s += l.Percent
			}
		}
	}
	return s
}

func dirOf(p string) string {
	d := path.Dir(p)
	if d == "." {
		return ""
	}
	return d
}

func newStack() Stack {
	return Stack{Name: "app", Frameworks: []string{}, Services: []string{}, ExtraPackages: []string{}, Evidence: []string{}, Info: map[string]string{}}
}

// scoreDep memberi skor sebuah file dependency sebagai kandidat aplikasi utama.
func scoreDep(a *Analysis, d DepFile) float64 {
	score := runtimeShare(a, d.Runtime)
	switch depth(d.Path) {
	case 0:
		score += 15
	case 1:
		score += 5
	}
	switch d.Kind {
	case "requirements.txt", "pyproject.toml", "pom.xml":
		score += 1
	}
	if isWorkspaceRoot(d) {
		score -= 30 // root monorepo biasanya hanya konfigurasi workspace
	}
	return score
}

func isWorkspaceRoot(d DepFile) bool {
	return d.Info["workspaces"] == "true" || d.Info["workspace"] == "true"
}

// isApp: package.json tanpa script start/build/dev/serve & tanpa main dianggap library.
func isApp(d DepFile) bool {
	if d.Runtime != "node" {
		return true
	}
	for _, k := range []string{"script:start", "script:build", "script:dev", "script:serve", "main"} {
		if d.Info[k] != "" {
			return true
		}
	}
	return false
}

var nonComponentDir = regexp.MustCompile(`(?i)(^|/)(tests?|e2e|examples?|samples?|docs?|scripts|tools|\.devcontainer|fixtures|benchmarks?)(/|$)|^(packages|libs?|shared|common)/`)

// inferStacks menentukan stack utama dan — untuk monorepo seperti backend/ + frontend/ —
// daftar komponen yang masing-masing perlu container sendiri.
func inferStacks(a *Analysis, files map[string]bool) (Stack, []Stack) {
	perDir := map[string]int{}
	for i, d := range a.DependencyFiles {
		if d.Runtime == "" || d.Runtime == "deno" {
			continue
		}
		dir := dirOf(d.Path)
		if j, ok := perDir[dir]; !ok || scoreDep(a, d) > scoreDep(a, a.DependencyFiles[j]) {
			perDir[dir] = i
		}
	}
	best, bestScore := -1, -1e9
	for _, i := range perDir {
		if s := scoreDep(a, a.DependencyFiles[i]); s > bestScore {
			best, bestScore = i, s
		}
	}
	primary := stackFor(a, files, best)

	comps := []Stack{}
	if i, ok := perDir[""]; ok && !isWorkspaceRoot(a.DependencyFiles[i]) {
		return primary, comps // root adalah aplikasi itu sendiri
	}
	var dirs []string
	for dir, i := range perDir {
		if dir == "" || strings.Count(dir, "/") > 1 || nonComponentDir.MatchString(dir) || !isApp(a.DependencyFiles[i]) {
			continue
		}
		dirs = append(dirs, dir)
	}
	if len(dirs) < 2 || len(dirs) > 5 {
		return primary, comps
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		c := stackFor(a, files, perDir[dir])
		comps = append(comps, c)
	}
	return primary, comps
}

// inferStack mengembalikan stack utama saja.
func inferStack(a *Analysis, files map[string]bool) Stack {
	st, _ := inferStacks(a, files)
	return st
}

func stackFor(a *Analysis, files map[string]bool, best int) Stack {
	st := newStack()
	if best < 0 {
		// Tidak ada file dependency: cek apakah situs statis.
		for _, idx := range []string{"index.html", "public/index.html", "docs/index.html", "src/index.html"} {
			if files[idx] {
				st.Runtime, st.StaticSite, st.Port = "static", true, 80
				st.OutputDir = dirOf(idx)
				st.Evidence = append(st.Evidence, "Tidak ada file dependency, ditemukan "+idx+" → situs statis")
				return st
			}
		}
		// Fallback dari bahasa utama.
		if rt := runtimeOfLang[a.PrimaryLanguage]; rt != "" {
			st.Runtime = rt
			st.Evidence = append(st.Evidence, "Ditebak dari bahasa utama "+a.PrimaryLanguage+" (tanpa file dependency)")
		}
		return st
	}

	main := a.DependencyFiles[best]
	st.Runtime = main.Runtime
	st.AppDir = dirOf(main.Path)
	st.Name = path.Base(st.AppDir)
	if st.AppDir == "" {
		st.Name = "app"
	}
	st.Evidence = append(st.Evidence, fmt.Sprintf("File dependency utama: %s (runtime %s)", main.Path, main.Runtime))

	// Kumpulkan semua file di folder aplikasi (dan root untuk hint versi/env).
	var group []DepFile
	var allPkgs []string
	hint := map[string]DepFile{}
	for _, d := range a.DependencyFiles {
		dd := dirOf(d.Path)
		if d.Runtime == st.Runtime && dd == st.AppDir {
			group = append(group, d)
			allPkgs = append(allPkgs, d.Packages...)
		}
		if d.Runtime == "" && (dd == st.AppDir || dd == "") {
			if _, exists := hint[d.Kind]; !exists || dd == st.AppDir {
				hint[d.Kind] = d
			}
		}
	}
	fwSet := map[string]bool{}
	for _, d := range group {
		for _, f := range d.Frameworks {
			fwSet[f] = true
		}
	}
	st.Frameworks = sortedKeys(fwSet)
	st.Services = detectServices(allPkgs)
	for _, k := range []string{".env.example", ".env.sample"} {
		if h, ok := hint[k]; ok {
			st.EnvFile = h.Path
			if p, err := strconv.Atoi(h.Info["port"]); err == nil {
				st.Port = p
			}
		}
	}

	has := func(rel string) bool { return files[path.Join(st.AppDir, rel)] }
	find := func(cands ...string) string {
		for _, c := range cands {
			if has(c) {
				return c
			}
		}
		return ""
	}
	fw := func(name string) bool { return fwSet[name] }
	pkgSet := map[string]bool{}
	for _, p := range allPkgs {
		pkgSet[strings.ToLower(p)] = true
	}
	setPort := func(p int) {
		if st.Port == 0 {
			st.Port = p
		}
	}

	// Prisma: cari schema.prisma di dalam folder aplikasi untuk tahu jenis database.
	for _, d := range a.DependencyFiles {
		if d.Kind != "schema.prisma" || (st.AppDir != "" && !strings.HasPrefix(d.Path, st.AppDir+"/")) {
			continue
		}
		rel := strings.TrimPrefix(d.Path, st.AppDir+"/")
		if st.AppDir == "" {
			rel = d.Path
		}
		st.Info["prismaSchema"] = rel
		svc := map[string]string{"postgresql": "postgres", "postgres": "postgres", "cockroachdb": "postgres", "mysql": "mysql", "mongodb": "mongodb"}[d.Info["dbProvider"]]
		if svc != "" && !containsStr(st.Services, svc) {
			st.Services = append(st.Services, svc)
			sort.Strings(st.Services)
		}
		st.Evidence = append(st.Evidence, "Prisma schema "+d.Path+" (database: "+defaultStr(d.Info["dbProvider"], "?")+")")
		break
	}

	switch st.Runtime {
	case "node":
		inferNode(&st, main, hint, has, fw, setPort)
	case "python":
		inferPython(&st, group, hint, files, find, fw, pkgSet, setPort)
	case "go":
		st.Version = majorMinor(main.Info["goVersion"], "1.23")
		var mains int
		st.Entrypoint, mains = goMain(files, st.AppDir)
		if mains > 1 {
			st.Info["goMains"] = strconv.Itoa(mains)
		}
		st.BuildTool = "go"
		if st.Port == 0 {
			st.Info["portGuess"] = "true" // port bawaan, boleh ditimpa port dari kode
		}
		setPort(8080)
	case "java":
		st.Version = defaultStr(main.Info["javaVersion"], "21")
		if main.Kind == "pom.xml" {
			st.BuildTool = "maven"
			st.Info["wrapper"] = boolStr(has("mvnw"))
		} else {
			st.BuildTool = "gradle"
			st.Info["wrapper"] = boolStr(has("gradlew"))
		}
		if main.Info["springBoot"] == "true" && !fw("Spring Boot") {
			st.Frameworks = append(st.Frameworks, "Spring Boot")
		}
		setPort(8080)
	case "php":
		st.Version = phpVersion(main.Info["phpConstraint"])
		st.PackageManager = "composer"
		if fw("Laravel") {
			st.Entrypoint = "public/index.php"
		}
		setPort(80)
	case "ruby":
		v := main.Info["rubyVersion"]
		if h, ok := hint[".ruby-version"]; ok && v == "" {
			v = h.Info["version"]
		}
		st.Version = majorMinor(strings.TrimPrefix(v, "ruby-"), "3.3")
		st.PackageManager = "bundler"
		if fw("Rails") {
			st.StartCommand = "bundle exec rails server -b 0.0.0.0 -p 3000"
		}
		setPort(3000)
	case "rust":
		st.Version = "1"
		st.Entrypoint = defaultStr(main.Info["packageName"], "app")
		if fw("Rocket") {
			setPort(8000)
		}
		setPort(8080)
	case "dotnet":
		tf := main.Info["targetFramework"]
		st.Version = strings.TrimPrefix(defaultStr(tf, "net8.0"), "net")
		st.Entrypoint = path.Base(main.Path)
		if main.Info["web"] == "true" {
			st.Frameworks = append(st.Frameworks, "ASP.NET Core")
		}
		setPort(8080)
	}
	sort.Strings(st.Frameworks)
	return st
}

func inferNode(st *Stack, main DepFile, hint map[string]DepFile, has func(string) bool, fw func(string) bool, setPort func(int)) {
	switch {
	case has("pnpm-lock.yaml"):
		st.PackageManager = "pnpm"
	case has("yarn.lock"):
		st.PackageManager = "yarn"
	case has("bun.lockb") || has("bun.lock"):
		st.PackageManager = "bun"
	default:
		st.PackageManager = "npm"
		st.Info["lockfile"] = boolStr(has("package-lock.json"))
	}
	v := main.Info["engineNode"]
	for _, k := range []string{".nvmrc", ".node-version"} {
		if h, ok := hint[k]; ok && v == "" {
			v = h.Info["version"]
		}
	}
	st.Version = nodeMajor(v)
	if main.Info["workspaces"] == "true" {
		st.Evidence = append(st.Evidence, "package.json memakai workspaces (monorepo) — periksa kembali perintah build")
	}
	if main.Info["startNeedsDevDeps"] == "true" {
		st.Info["keepDevDeps"] = "true"
		st.Evidence = append(st.Evidence, "Script start memakai '"+main.Info["startTool"]+"' dari devDependencies → devDependencies dipertahankan")
	}

	run := st.PackageManager + " run "
	if st.PackageManager == "npm" {
		run = "npm run "
	}
	if _, ok := main.Info["script:build"]; ok {
		st.BuildCommand = run + "build"
	}

	server := fw("Next.js") || fw("Nuxt") || fw("NestJS") || fw("Express") || fw("Fastify") || fw("Koa") ||
		fw("Hono") || fw("SvelteKit") || fw("Remix") || fw("Socket.IO")
	spa := fw("Vite") || fw("Create React App") || fw("Angular") || fw("Vue CLI") || fw("Gatsby") || fw("Astro")

	// Sub-path situs (mis. GitHub Pages "/nama-repo"): semua link aset di HTML berawalan path ini.
	cfg, hasCfg := hint["build-config"]
	hasCfg = hasCfg && dirOf(cfg.Path) == st.AppDir
	if hasCfg && cfg.Info["basePath"] != "" {
		st.Info["basePath"] = cfg.Info["basePath"]
		ev := cfg.Path + " menyajikan situs di sub-path " + cfg.Info["basePath"]
		if e := cfg.Info["basePathEnv"]; e != "" {
			st.Info["basePathEnv"] = e
			ev += " (nilainya bergantung pada env " + e + ")"
		}
		st.Evidence = append(st.Evidence, ev)
	} else if bp := main.Info["homepageBasePath"]; bp != "" && fw("Create React App") {
		st.Info["basePath"] = bp
		st.Evidence = append(st.Evidence, "\"homepage\" di package.json → situs disajikan di sub-path "+bp)
	}
	if fw("Next.js") && hasCfg && cfg.Info["staticExport"] == "true" && st.BuildCommand != "" {
		// next.config output: "export" → HTML statis di out/; "next start" tidak bisa dipakai.
		st.StaticSite = true
		st.OutputDir = "out"
		setPort(80)
		st.Evidence = append(st.Evidence, cfg.Path+" memakai output: \"export\" → build statis (folder out/) lalu disajikan Nginx")
		return
	}

	switch {
	case spa && !server && st.BuildCommand != "":
		st.StaticSite = true
		switch {
		case fw("Create React App"):
			st.OutputDir = "build"
		case fw("Angular"):
			st.OutputDir = "dist/" + main.Info["name"] + "/browser"
		case fw("Gatsby"):
			st.OutputDir = "public"
		default:
			st.OutputDir = "dist"
		}
		if h, ok := hint["build-config"]; ok && dirOf(h.Path) == st.AppDir && h.Info["outDir"] != "" {
			st.OutputDir = h.Info["outDir"]
			st.Evidence = append(st.Evidence, "Folder output build dari "+h.Path+": "+st.OutputDir)
			if strings.HasPrefix(st.OutputDir, "../") {
				st.Info["outDirOutside"] = path.Join(st.AppDir, st.OutputDir)
			}
		}
		setPort(80)
		st.Evidence = append(st.Evidence, "Framework frontend tanpa server → build statis lalu disajikan Nginx")
	case fw("Next.js"):
		st.StartCommand = run + "start"
		setPort(3000)
	case fw("Nuxt"):
		st.StartCommand = "node .output/server/index.mjs"
		setPort(3000)
	case fw("Astro"):
		st.StartCommand = "node ./dist/server/entry.mjs"
		setPort(4321)
	default:
		entry := nodeEntry(main.Info["main"], has)
		if entry != "" {
			st.Entrypoint = entry
		}
		if _, ok := main.Info["script:start"]; ok {
			st.StartCommand = run + "start"
		} else {
			st.StartCommand = "node " + defaultStr(entry, defaultStr(main.Info["main"], "index.js"))
			if entry != "" && main.Info["main"] != "" && entry != path.Clean(main.Info["main"]) {
				st.Evidence = append(st.Evidence, "\"main\" di package.json ("+main.Info["main"]+") tidak ada; file yang ada: "+entry)
			}
		}
		if st.Port == 0 {
			st.Info["portGuess"] = "true" // port bawaan, boleh ditimpa port dari kode
		}
		setPort(3000)
	}
}

func inferPython(st *Stack, group []DepFile, hint map[string]DepFile, files map[string]bool, find func(...string) string, fw func(string) bool, pkgs map[string]bool, setPort func(int)) {
	st.PackageManager = "pip"
	for _, d := range group {
		switch {
		case d.Kind == "pyproject.toml" && d.Info["tool"] == "poetry":
			st.PackageManager = "poetry"
		case d.Kind == "pyproject.toml" && d.Info["tool"] == "uv":
			st.PackageManager = "uv"
		case d.Kind == "pipfile" && st.PackageManager == "pip":
			st.PackageManager = "pipenv"
		}
		// Utamakan requirements.txt; requirements-dev.txt dll. hanya jika tidak ada yang lain.
		if d.Kind == "requirements.txt" && (st.Info["requirements"] == "" || path.Base(d.Path) == "requirements.txt") {
			st.Info["requirements"] = path.Base(d.Path)
		}
		if v := d.Info["requiresPython"]; v != "" {
			st.Info["requiresPython"] = v
		}
	}
	if st.Info["requirements"] != "" {
		st.PackageManager = "pip" // requirements.txt paling sederhana & pasti
	}
	v := ""
	for _, k := range []string{".python-version", "runtime.txt"} {
		if h, ok := hint[k]; ok {
			v = h.Info["version"]
		}
	}
	if v == "" {
		v = pythonFromConstraint(st.Info["requiresPython"])
	}
	if v == "" {
		// Tanpa versi eksplisit: dependensi lama yang di-pin (Flask 1.0, Jinja2 2.10, Django 2.x)
		// rusak di Python terbaru, jadi pilih versi Python dari zamannya.
		if pv, why := pythonForOldPins(group); pv != "" {
			v = pv
			st.Evidence = append(st.Evidence, "Dependensi lama ("+why+") tidak jalan di Python terbaru → Python "+pv)
		}
	}
	st.Version = majorMinor(v, "3.12")

	needs := func(p string) {
		if !pkgs[p] {
			st.ExtraPackages = append(st.ExtraPackages, p)
		}
	}
	switch {
	case fw("Django"):
		wsgi := ""
		for f := range files {
			rel := f
			if st.AppDir != "" {
				if !strings.HasPrefix(f, st.AppDir+"/") {
					continue
				}
				rel = strings.TrimPrefix(f, st.AppDir+"/")
			}
			if strings.HasSuffix(rel, "/wsgi.py") && strings.Count(rel, "/") <= 2 && !isIgnored(rel) {
				if wsgi == "" || len(rel) < len(wsgi) {
					wsgi = rel
				}
			}
		}
		mod := "config.wsgi"
		if wsgi != "" {
			mod = strings.ReplaceAll(strings.TrimSuffix(wsgi, ".py"), "/", ".")
		}
		st.Entrypoint = mod
		st.StartCommand = "gunicorn " + mod + ":application --bind 0.0.0.0:8000"
		needs("gunicorn")
		setPort(8000)
	case fw("FastAPI"):
		f := find("main.py", "app/main.py", "src/main.py", "app.py", "api/main.py", "src/app/main.py")
		mod := strings.ReplaceAll(strings.TrimSuffix(defaultStr(f, "main.py"), ".py"), "/", ".") + ":app"
		st.Entrypoint = mod
		st.StartCommand = "uvicorn " + mod + " --host 0.0.0.0 --port 8000"
		needs("uvicorn")
		setPort(8000)
	case fw("Flask"):
		f := find("app.py", "wsgi.py", "run.py", "main.py", "app/__init__.py", "src/app.py")
		mod := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(defaultStr(f, "app.py"), "/__init__.py"), ".py"), "/", ".") + ":app"
		st.Entrypoint = mod
		st.StartCommand = "gunicorn --bind 0.0.0.0:8000 " + mod
		needs("gunicorn")
		setPort(8000)
	case fw("Streamlit"):
		f := defaultStr(find("streamlit_app.py", "app.py", "main.py", "Home.py"), "app.py")
		st.Entrypoint = f
		st.StartCommand = "streamlit run " + f + " --server.port=8501 --server.address=0.0.0.0"
		setPort(8501)
	case fw("Gradio"):
		f := defaultStr(find("app.py", "main.py"), "app.py")
		st.Entrypoint = f
		st.StartCommand = "python " + f
		setPort(7860)
	default:
		f := defaultStr(find("main.py", "app.py", "run.py", "manage.py", "src/main.py"), "main.py")
		st.Entrypoint = f
		st.StartCommand = "python " + f
	}
}

var oldPinRe = regexp.MustCompile(`(?im)^\s*(flask|jinja2|werkzeug|markupsafe|django)\s*==\s*(\d+)\.(\d+)`)

// pythonForOldPins: versi Python maksimum yang masih didukung paket lama yang di-pin
// di requirements.txt ("" jika tidak ada pin lama).
func pythonForOldPins(group []DepFile) (string, string) {
	best, why := "", ""
	for _, d := range group {
		if d.Kind != "requirements.txt" {
			continue
		}
		for _, m := range oldPinRe.FindAllStringSubmatch(d.pinText(), -1) {
			major, _ := strconv.Atoi(m[2])
			minor, _ := strconv.Atoi(m[3])
			pkg := strings.ToLower(m[1])
			v := ""
			switch {
			case pkg == "django" && (major < 2 || major == 2 && minor < 2):
				v = "3.7"
			case pkg == "django" && major < 3,
				pkg == "jinja2" && (major < 2 || major == 2 && minor < 11),
				pkg == "markupsafe" && major < 2,
				pkg == "werkzeug" && major < 1,
				pkg == "flask" && (major < 1 || major == 1 && minor < 1):
				v = "3.8"
			}
			if v != "" && (best == "" || v < best) {
				best, why = v, m[1]+"=="+m[2]+"."+m[3]
			}
		}
		// Paket berekstensi C yang versi lamanya belum punya wheel untuk Python 3.12: di image slim
		// (tanpa gcc) pip gagal mengompilasinya. Python 3.11 masih punya wheel untuk semuanya.
		for _, m := range wheelPinRe.FindAllStringSubmatch(d.pinText(), -1) {
			pkg := strings.ToLower(m[1])
			if min, ok := py312Wheels[pkg]; ok && versionLess(m[2], min) && (best == "" || versionLess("3.11", best)) {
				best, why = "3.11", m[1]+"=="+m[2]
			}
		}
	}
	return best, why
}

var wheelPinRe = regexp.MustCompile(`(?im)^\s*([A-Za-z0-9_.-]+)\s*==\s*([0-9][0-9A-Za-z.]*)`)

// py312Wheels: versi pertama yang menyediakan wheel cp312.
var py312Wheels = map[string]string{
	"multidict": "6.0.5", "yarl": "1.9.3", "frozenlist": "1.4.1", "aiohttp": "3.9.0", "greenlet": "3.0.0",
	"psycopg2-binary": "2.9.9", "numpy": "1.26.0", "pandas": "2.1.1", "uvloop": "0.18.0", "cffi": "1.16.0",
}

// versionLess membandingkan versi numerik "a.b.c" (akhiran seperti ".post1" diabaikan).
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		x, y := 0, 0
		if i < len(pa) {
			x = leadingInt(pa[i])
		}
		if i < len(pb) {
			y = leadingInt(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func leadingInt(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// goMain mencari paket main: root, cmd/*, atau main.go paling dangkal.
// goMain memilih package main yang di-build dan mengembalikan jumlah kandidat.
func goMain(files map[string]bool, appDir string) (string, int) {
	prefix := ""
	if appDir != "" {
		prefix = appDir + "/"
	}
	if files[prefix+"main.go"] {
		return ".", 1
	}
	var cands []string
	for f := range files {
		if !strings.HasPrefix(f, prefix) || !strings.HasSuffix(f, "/main.go") || isIgnored(f) {
			continue
		}
		cands = append(cands, strings.TrimPrefix(path.Dir(f), prefix))
	}
	sort.Slice(cands, func(i, j int) bool {
		ci, cj := strings.HasPrefix(cands[i], "cmd/"), strings.HasPrefix(cands[j], "cmd/")
		if ci != cj {
			return ci
		}
		if depth(cands[i]) != depth(cands[j]) {
			return depth(cands[i]) < depth(cands[j])
		}
		return cands[i] < cands[j]
	})
	if len(cands) > 0 {
		return "./" + cands[0], len(cands)
	}
	return ".", 0
}

// ---------- helper versi ----------

var numRe = regexp.MustCompile(`(\d+)(?:\.(\d+))?`)

func majorMinor(v, def string) string {
	m := numRe.FindStringSubmatch(v)
	if m == nil {
		return def
	}
	if m[2] == "" {
		return m[1]
	}
	return m[1] + "." + m[2]
}

func nodeMajor(v string) string {
	m := numRe.FindStringSubmatch(v)
	if m == nil {
		return "22"
	}
	major, _ := strconv.Atoi(m[1])
	if major < 18 { // versi lama/EOL → naikkan ke LTS
		return "22"
	}
	return m[1]
}

func pythonFromConstraint(c string) string {
	m := numRe.FindStringSubmatch(c)
	if m == nil || m[2] == "" {
		return ""
	}
	minor, _ := strconv.Atoi(m[2])
	if strings.HasPrefix(strings.TrimSpace(c), ">") && minor < 12 {
		return "3.12" // batas bawah lebih rendah → pakai versi stabil yang memenuhi
	}
	return m[1] + "." + m[2]
}

func phpVersion(c string) string {
	m := numRe.FindStringSubmatch(c)
	if m == nil || m[2] == "" {
		return "8.3"
	}
	if minor, _ := strconv.Atoi(m[2]); m[1] == "8" && minor < 2 && strings.ContainsAny(c, "^>") {
		return "8.3"
	}
	return m[1] + "." + m[2]
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func defaultStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
