package analyzer

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"repocontainer/internal/repo"
)

// CodeFacts adalah fakta yang dibaca langsung dari kode sumber (bukan tebakan dari
// file dependency): port yang di-listen, nama env yang dibaca, dan host yang di-hardcode
// di URL koneksi database/cache. AI memakainya agar konfigurasi cocok dengan kode.
type CodeFacts struct {
	Files    []string  `json:"files"`              // file yang dibaca
	Port     int       `json:"port,omitempty"`     // port listen yang tertulis di kode
	EnvVars  []string  `json:"envVars,omitempty"`  // nama env yang dibaca kode
	Hosts    []HostRef `json:"hosts,omitempty"`    // host di URL koneksi yang di-hardcode
	App      string    `json:"app,omitempty"`      // objek aplikasi web, mis. "app/routes.py: app = Flask(...)"
	MainRun  *MainRun  `json:"mainRun,omitempty"`  // server dijalankan dari blok if __name__ == "__main__"
	Launch   *Launch   `json:"launch,omitempty"`   // perintah server di skrip start repo (boot.sh, Procfile, …)
	// Routes: path GET/route tanpa parameter yang didaftarkan kode (mis. "/ping", "/"); RoutePrefixes:
	// prefix grup/router (mis. "/api", "/articles") yang mungkin digabung dengan route di file lain.
	Routes        []string `json:"routes,omitempty"`
	RoutePrefixes []string `json:"routePrefixes,omitempty"`
	Snippets []string  `json:"snippets,omitempty"` // baris kode relevan "file:baris: kode"

	appFile, appVar string
	appFiles        map[string]bool // semua file yang membuat objek app
}

// Launch: perintah server yang ditulis penulis repo di skrip start (mis. boot.sh:
// "exec gunicorn -b :5000 microblog:app"). Port & modulnya lebih tepercaya daripada tebakan.
type Launch struct {
	File    string `json:"file"`
	Command string `json:"command"`
	Port    int    `json:"port,omitempty"`
	Module  string `json:"module,omitempty"`
}

// launchFiles: skrip start yang umum dipakai untuk menjalankan server di container/PaaS.
var launchFiles = map[string]bool{
	"boot.sh": true, "start.sh": true, "run.sh": true, "entrypoint.sh": true, "docker-entrypoint.sh": true,
	"procfile": true, "start": true,
}

var (
	// r.GET("/ping", …), router.get('/', …), @app.get("/items"), @bp.route("/"), http.HandleFunc("/x", …)
	routeRe = regexp.MustCompile("(?:\\.|@[\\w.]*\\.)(?:GET|Get|get|route|api_route|HandleFunc|Handle)\\(\\s*[\"'`](/[^\"'`\\s]*)[\"'`]")
	// r.Group("/api"), app.use('/api/users', …), include_router(r, prefix="/v1"), Blueprint(..., url_prefix="/auth")
	routePrefixRe = regexp.MustCompile("(?:\\.(?:Group|group|use|include_router|register_blueprint|mount|Route)\\(\\s*[\"'`](/[^\"'`\\s]*)[\"'`])|(?:\\b(?:url_)?prefix\\s*=\\s*[\"'](/[^\"']*)[\"'])")
)

const (
	maxRoutes       = 30
	maxRoutePrefixs = 15
)

// cleanRoute menolak path berparameter (:id, {id}, <int:id>, *) yang tidak bisa dicoba begitu saja.
func cleanRoute(p string) string {
	if strings.ContainsAny(p, ":{}<>*$") {
		return ""
	}
	return p
}

func appendUniq(list []string, s string, max int) []string {
	if s == "" || len(list) >= max {
		return list
	}
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

var (
	launchRe       = regexp.MustCompile(`\b(gunicorn|uvicorn|hypercorn|daphne|waitress-serve)\b.*`)
	launchPortRe   = regexp.MustCompile(`(?:^|\s)(?:-b|--bind|--port|-p|--listen)(?:\s+|=)(?:[\w.\[\]-]*:)?(\d{2,5})\b`)
	launchModuleRe = regexp.MustCompile(`(?:^|\s)([A-Za-z_][\w.]*:[A-Za-z_]\w*(?:\(\))?)(?:\s|$)`)
)

func parseLaunch(file, line string) *Launch {
	m := launchRe.FindString(line)
	if m == "" {
		return nil
	}
	l := &Launch{File: file, Command: strings.TrimSpace(m)}
	if pm := launchPortRe.FindStringSubmatch(m); pm != nil {
		l.Port, _ = strconv.Atoi(pm[1])
	}
	if mm := launchModuleRe.FindStringSubmatch(m); mm != nil {
		l.Module = mm[1]
	}
	return l
}

// MainRun: file Python yang menjalankan server sendiri (app.run / uvicorn.run) di blok
// __main__. Setup berisi panggilan lain di blok itu (mis. init_db(database)) yang TIDAK
// dijalankan bila aplikasi distart lewat gunicorn/uvicorn dengan path modul.
type MainRun struct {
	File  string   `json:"file"`
	Host  string   `json:"host,omitempty"`
	Port  int      `json:"port,omitempty"`
	Setup []string `json:"setup,omitempty"`
}

// HostRef: kode menghubungi host ini (mis. mongodb://…@mongo:27017 → mongo).
type HostRef struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	File   string `json:"file"`
}

const (
	maxCodeFiles    = 8
	maxCodeSnippets = 24
	maxCodeBytes    = 128 << 10
)

var codeExts = map[string][]string{
	"node":   {".js", ".mjs", ".cjs", ".ts", ".mts"},
	"python": {".py"},
	"go":     {".go"},
	"ruby":   {".rb"},
	"php":    {".php"},
	"java":   {".java", ".kt", ".properties", ".yml", ".yaml"},
}

var (
	envReadRes = []*regexp.Regexp{
		regexp.MustCompile(`process\.env\.([A-Za-z_][A-Za-z0-9_]*)`),
		regexp.MustCompile(`process\.env\[\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]\s*\]`),
		regexp.MustCompile(`os\.(?:getenv|environ\.get)\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`),
		regexp.MustCompile(`os\.environ\[\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]\s*\]`),
		regexp.MustCompile(`os\.(?:Getenv|LookupEnv)\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`),
		regexp.MustCompile(`System\.getenv\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`),
		regexp.MustCompile(`ENV(?:\.fetch\(|\[)\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`),
		regexp.MustCompile(`\bgetenv\(\s*['"]([A-Za-z_][A-Za-z0-9_]*)['"]`),
	}
	// Placeholder env Spring di application.yml/properties: ${DB_URL:default}.
	springEnvRe = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)(?::[^}]*)?\}`)
	// Objek app langsung (Flask(__name__)) atau lewat app factory (app = create_app()).
	pyAppRe      = regexp.MustCompile(`^([A-Za-z_]\w*)\s*=\s*(Flask|FastAPI|Quart|Sanic|Starlette|create_app|make_app|get_app|build_app)\(`)
	pyMainRe     = regexp.MustCompile(`^if\s+__name__\s*==\s*['"]__main__['"]\s*:`)
	pyRunRe      = regexp.MustCompile(`(?:\.run|uvicorn\.run|\.run_server)\(`)
	pyRunPortRe  = regexp.MustCompile(`port\s*=\s*(\d{2,5})\b`)
	pyRunHostRe  = regexp.MustCompile(`host\s*=\s*['"]([^'"]+)['"]`)
	pyCallRe     = regexp.MustCompile(`^[\w.]+\(`)
	pyEnvOnlyRe  = regexp.MustCompile(`^\w+\s*=\s*os\.(?:environ\.get|getenv)\(`)
	connURLRe = regexp.MustCompile(`\b(mongodb(?:\+srv)?|postgres(?:ql)?|mysql|mariadb|redis|rediss|amqps?)://([^\s'"` + "`" + `]+)`)
	// Port listen Node: app.listen(10001), const PORT = 10001, process.env.PORT || 10001.
	nodePortRes = []*regexp.Regexp{
		regexp.MustCompile(`\.listen\(\s*(\d{2,5})\b`),
		regexp.MustCompile(`(?i)\b(?:const|let|var)\s+port\s*=\s*(?:process\.env\.PORT\s*(?:\|\||\?\?)\s*)?['"]?(\d{2,5})\b`),
		regexp.MustCompile(`process\.env\.PORT\s*(?:\|\||\?\?)\s*['"]?(\d{2,5})\b`),
	}
)

// pickCodeFiles memilih file kode yang paling mungkin berisi konfigurasi: entrypoint,
// file server/app/index, lalu file bernama db/database/config/settings/connection.
func pickCodeFiles(st *Stack, files map[string]bool) []string {
	exts := codeExts[st.Runtime]
	if len(exts) == 0 {
		return nil
	}
	type cand struct {
		p     string
		score int
	}
	var cands []cand
	prefix := ""
	if st.AppDir != "" {
		prefix = st.AppDir + "/"
	}
	entry := ""
	if st.Entrypoint != "" {
		entry = path.Join(st.AppDir, st.Entrypoint)
		if mod, _, ok := strings.Cut(st.Entrypoint, ":"); ok && st.Runtime == "python" {
			// "app:app" → app.py atau app/__init__.py: file ini harus dibaca untuk memastikan objek app-nya ada.
			p := path.Join(st.AppDir, strings.ReplaceAll(mod, ".", "/"))
			entry = p + ".py"
			if !files[entry] {
				entry = path.Join(p, "__init__.py")
			}
		}
	}
	for p := range files {
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		rel := strings.TrimPrefix(p, prefix)
		if strings.Count(rel, "/") > 3 || isTestOrVendor(rel) {
			continue
		}
		if !strings.Contains(rel, "/") && launchFiles[strings.ToLower(rel)] {
			cands = append(cands, cand{p, 70}) // skrip start di root aplikasi
			continue
		}
		ext := strings.ToLower(path.Ext(p))
		ok := false
		for _, e := range exts {
			ok = ok || ext == e
		}
		if !ok {
			continue
		}
		base := strings.ToLower(strings.TrimSuffix(path.Base(p), path.Ext(p)))
		score := 0
		switch {
		case p == entry || strings.HasPrefix(p, entry+"/") && base == "main":
			score = 100
		case base == "server" || base == "app" || base == "index" || base == "main" || base == "wsgi" || base == "asgi":
			score = 60
		case base == "run" || base == "routes" || base == "views" || base == "api" || base == "application" || base == "manage" ||
			base == "router" || base == "routers" || base == "urls":
			score = 55
		case strings.Contains(base, "database") || base == "db" || strings.Contains(base, "mongo") || strings.Contains(base, "connection") ||
			strings.Contains(base, "config") || base == "settings" || strings.HasPrefix(base, "application") || base == "env":
			score = 50
		case (st.Runtime == "python" || st.Runtime == "go") && !strings.Contains(rel, "/"):
			// Modul Python di root (mis. microblog.py: app = create_app()) atau file package main Go
			// yang tidak bernama main.go (mis. hello.go berisi router & grup route).
			score = 45
			if st.Runtime == "go" && (st.Entrypoint == "" || st.Entrypoint == ".") {
				score = 65
			}
		default:
			continue
		}
		score -= strings.Count(rel, "/") * 5
		if st.Runtime == "java" && ext != ".java" && ext != ".kt" && !strings.HasPrefix(base, "application") {
			continue
		}
		cands = append(cands, cand{p, score})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].p < cands[j].p
	})
	var out []string
	for i := 0; i < len(cands) && i < maxCodeFiles; i++ {
		out = append(out, cands[i].p)
	}
	sort.Strings(out)
	return out
}

func isTestOrVendor(rel string) bool {
	for _, seg := range strings.Split(strings.ToLower(rel), "/") {
		switch seg {
		case "node_modules", "vendor", "test", "tests", "__tests__", "spec", "e2e", "dist", "build", "public", "static", "migrations", "examples", "docs":
			return true
		}
	}
	b := strings.ToLower(path.Base(rel))
	return strings.Contains(b, ".test.") || strings.Contains(b, ".spec.") || strings.HasPrefix(b, "test_") || strings.HasSuffix(b, "_test.go")
}

// extractFacts membaca satu file kode dan menambahkan faktanya ke cf.
func extractFacts(cf *CodeFacts, runtime, file, src string, envSeen map[string]bool) {
	if launchFiles[strings.ToLower(path.Base(file))] {
		for i, line := range strings.Split(src, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "#") {
				continue
			}
			// Skrip yang menyebut port (boot.sh: -b :5000) lebih informatif daripada Procfile ($PORT).
			if l := parseLaunch(file, t); l != nil && (cf.Launch == nil || cf.Launch.Port == 0 && l.Port > 0) {
				cf.Launch = l
				if len(cf.Snippets) < maxCodeSnippets {
					cf.Snippets = append(cf.Snippets, file+":"+strconv.Itoa(i+1)+": "+t)
				}
			}
		}
		return
	}
	inMain, mainIndent, runFound := false, -1, false
	var mr *MainRun
	defer func() {
		if mr != nil && runFound && cf.MainRun == nil {
			cf.MainRun = mr
		}
	}()
	for i, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") {
			continue
		}
		relevant := false
		if runtime == "python" {
			ind := len(line) - len(strings.TrimLeft(line, " \t"))
			if inMain && ind <= mainIndent {
				inMain = false
			}
			switch {
			case pyMainRe.MatchString(t):
				inMain, mainIndent, relevant = true, ind, true
				if mr == nil {
					mr = &MainRun{File: file}
				}
			case ind == 0 && pyAppRe.MatchString(t):
				m := pyAppRe.FindStringSubmatch(t)
				if cf.appFiles == nil {
					cf.appFiles = map[string]bool{}
				}
				cf.appFiles[file] = true
				if cf.appFile == "" {
					cf.appFile, cf.appVar = file, m[1]
					cf.App = file + ": " + t
				}
				relevant = true
			case inMain:
				relevant = true
				if pyRunRe.MatchString(t) {
					runFound = true
					if pm := pyRunPortRe.FindStringSubmatch(t); pm != nil && mr.Port == 0 {
						mr.Port, _ = strconv.Atoi(pm[1])
					}
					if hm := pyRunHostRe.FindStringSubmatch(t); hm != nil {
						mr.Host = hm[1]
					}
				} else if pyCallRe.MatchString(t) && !pyEnvOnlyRe.MatchString(t) {
					mr.Setup = append(mr.Setup, t)
				}
			}
		}
		res := envReadRes
		if runtime == "java" {
			res = append(append([]*regexp.Regexp{}, envReadRes...), springEnvRe)
		}
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(t, -1) {
				relevant = true
				if !envSeen[m[1]] {
					envSeen[m[1]] = true
					cf.EnvVars = append(cf.EnvVars, m[1])
				}
			}
		}
		readsEnv := relevant
		for _, m := range connURLRe.FindAllStringSubmatch(t, -1) {
			relevant = true
			// localhost sebagai nilai default env (os.getenv("X", "…localhost…")) bisa ditimpa env: bukan masalah.
			if h := urlHost(m[2]); h != "" && !(readsEnv && isLocalHost(h)) {
				cf.Hosts = appendHost(cf.Hosts, HostRef{Scheme: m[1], Host: h, File: file})
			}
		}
		for _, m := range routeRe.FindAllStringSubmatch(t, -1) {
			if r := cleanRoute(m[1]); r != "/" {
				cf.Routes = appendUniq(cf.Routes, r, maxRoutes)
			}
		}
		for _, m := range routePrefixRe.FindAllStringSubmatch(t, -1) {
			p := m[1] + m[2]
			if p = strings.TrimRight(cleanRoute(p), "/"); p != "" {
				cf.RoutePrefixes = appendUniq(cf.RoutePrefixes, p, maxRoutePrefixs)
			}
		}
		if runtime == "node" {
			relevant = relevant || strings.Contains(t, ".listen(")
			for _, re := range nodePortRes {
				if m := re.FindStringSubmatch(t); m != nil {
					relevant = true
					if p, err := strconv.Atoi(m[1]); err == nil && p > 0 && p <= 65535 && cf.Port == 0 {
						cf.Port = p
					}
				}
			}
		}
		if relevant && len(cf.Snippets) < maxCodeSnippets {
			if len(t) > 200 {
				t = t[:200] + "…"
			}
			cf.Snippets = append(cf.Snippets, file+":"+strconv.Itoa(i+1)+": "+t)
		}
	}
}

// urlHost mengambil host dari bagian URL setelah "scheme://". Host berupa template
// (${...}, {var}, %s) diabaikan karena nilainya berasal dari env.
func urlHost(rest string) string {
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	end := strings.IndexAny(rest, ":/?,;)")
	if end >= 0 {
		rest = rest[:end]
	}
	if rest == "" || strings.ContainsAny(rest, "${}%<>+*") {
		return ""
	}
	return rest
}

func appendHost(hs []HostRef, h HostRef) []HostRef {
	for _, x := range hs {
		if x.Host == h.Host && x.Scheme == h.Scheme {
			return hs
		}
	}
	return append(hs, h)
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "0.0.0.0" || h == "::1"
}

// applyCodeFacts membaca beberapa file kode tiap stack dan menyimpan faktanya di
// Stack.Code. Port bawaan Node (tebakan 3000) ditimpa port yang tertulis di kode.
func applyCodeFacts(ctx context.Context, c *repo.Client, r *repo.Repo, a *Analysis, files map[string]bool) {
	stacks := []*Stack{&a.Stack}
	for i := range a.Components {
		stacks = append(stacks, &a.Components[i])
	}
	var wg sync.WaitGroup
	for _, st := range stacks {
		if st.Runtime == "" || st.StaticSite {
			continue
		}
		paths := pickCodeFiles(st, files)
		if len(paths) == 0 {
			continue
		}
		wg.Add(1)
		go func(st *Stack, paths []string) {
			defer wg.Done()
			srcs := make([]string, len(paths))
			var fw sync.WaitGroup
			for i, p := range paths {
				fw.Add(1)
				go func(i int, p string) {
					defer fw.Done()
					if s, err := c.ReadFile(ctx, r, p, maxCodeBytes); err == nil {
						srcs[i] = s
					}
				}(i, p)
			}
			fw.Wait()
			cf := &CodeFacts{}
			seen := map[string]bool{}
			for i, p := range paths {
				if srcs[i] == "" {
					continue
				}
				cf.Files = append(cf.Files, p)
				extractFacts(cf, st.Runtime, p, srcs[i], seen)
			}
			if len(cf.Files) == 0 {
				return
			}
			st.Code = cf
		}(st, paths)
	}
	wg.Wait()

	for _, st := range stacks {
		cf := st.Code
		if cf == nil {
			continue
		}
		if st.Runtime == "python" {
			applyPythonEntry(st, cf, files)
		}
		if cf.Port > 0 && st.Info["portGuess"] == "true" && cf.Port != st.Port {
			st.Port = cf.Port
			st.Evidence = append(st.Evidence, "Port "+strconv.Itoa(cf.Port)+" dibaca dari kode")
			delete(st.Info, "portGuess")
		}
		if len(cf.EnvVars) > 0 {
			st.Evidence = append(st.Evidence, "Kode membaca env: "+strings.Join(cf.EnvVars, ", "))
		}
		for _, h := range cf.Hosts {
			if isLocalHost(h.Host) {
				a.Warnings = append(a.Warnings, h.File+" menghubungi "+h.Scheme+" di "+h.Host+" (hardcode). Di dalam container, localhost adalah container itu sendiri; alamat ini perlu diganti/diatur lewat env.")
				continue
			}
			st.Evidence = append(st.Evidence, h.File+" menghubungi "+h.Scheme+" di host \""+h.Host+"\" (hardcode) → nama service compose harus \""+h.Host+"\"")
		}
	}
}

// applyPythonEntry mengoreksi perintah start Python dengan fakta dari kode:
//   - jika blok __main__ menjalankan setup (mis. init_db) sebelum app.run, atau modul tebakan
//     (app:app) tidak ada, aplikasi distart dengan "python <file>" seperti yang dimaksud penulisnya,
//     memakai port dari app.run(port=…);
//   - jika tidak, path modul gunicorn/uvicorn diganti ke file yang benar-benar membuat objek app.
func applyPythonEntry(st *Stack, cf *CodeFacts, files map[string]bool) {
	rel := func(p string) string {
		if st.AppDir != "" {
			return strings.TrimPrefix(p, st.AppDir+"/")
		}
		return p
	}
	exists := func(mod string) bool {
		p := strings.ReplaceAll(mod, ".", "/")
		return files[path.Join(st.AppDir, p+".py")] || files[path.Join(st.AppDir, p, "__init__.py")]
	}
	if l := cf.Launch; l != nil && (l.Module != "" || l.Port > 0) {
		// Skrip start buatan penulis repo adalah cara menjalankan yang dimaksud: ikuti port & modulnya.
		st.Evidence = append(st.Evidence, l.File+" menjalankan server: "+l.Command)
		if l.Port == 0 {
			// Tanpa port (Procfile memakai $PORT): gunicorn default listen di 127.0.0.1:8000, tidak
			// terjangkau dari luar container. Pakai modulnya saja dengan bind 0.0.0.0 di port stack.
			if strings.HasPrefix(st.StartCommand, "gunicorn") || strings.HasPrefix(st.StartCommand, "uvicorn") {
				st.StartCommand = strings.Replace(st.StartCommand, st.Entrypoint, l.Module, 1)
			}
			st.Entrypoint = l.Module
			return
		}
		if l.Module != "" {
			st.Entrypoint = l.Module
		}
		st.StartCommand = strings.TrimPrefix(l.Command, "exec ")
		if l.Port > 0 && l.Port != st.Port {
			st.Port = l.Port
			st.Evidence = append(st.Evidence, "Port "+strconv.Itoa(l.Port)+" dibaca dari "+l.File)
		}
		return
	}
	mod, _, isModule := strings.Cut(st.Entrypoint, ":")
	modFile := func(m string) string {
		p := path.Join(st.AppDir, strings.ReplaceAll(m, ".", "/"))
		if files[p+".py"] {
			return p + ".py"
		}
		return path.Join(p, "__init__.py")
	}
	entryOK := true
	switch {
	case isModule:
		// Modul ada, tetapi jika file itu sudah dibaca dan tidak membuat objek app (mis. paket app/
		// yang hanya berisi create_app), path modul gunicorn tetap salah.
		entryOK = exists(mod) && (cf.appFile == "" || cf.appFiles[modFile(mod)] || !containsStr(cf.Files, modFile(mod)))
	case strings.HasSuffix(st.Entrypoint, ".py"):
		entryOK = files[path.Join(st.AppDir, st.Entrypoint)]
	}
	mr := cf.MainRun
	if mr != nil && (mr.Host == "" || mr.Host == "localhost" || mr.Host == "127.0.0.1") {
		// app.run() tanpa host=0.0.0.0 hanya listen di localhost container: "python file" tidak bisa
		// diakses dari luar. AI yang memilih caranya (mis. jalankan setup lalu gunicorn).
		st.Evidence = append(st.Evidence, mr.File+" menjalankan server di blok __main__ tanpa host 0.0.0.0 (hanya localhost container)")
		mr = nil
	}
	if mr != nil && (len(mr.Setup) > 0 || !entryOK) {
		if mr.Port == 0 && containsStr(st.Frameworks, "Flask") {
			mr.Port = 5000 // default app.run() Flask
		}
		f := rel(mr.File)
		var extra []string
		for _, p := range st.ExtraPackages {
			if p != "gunicorn" {
				extra = append(extra, p)
			}
		}
		st.ExtraPackages = extra
		st.Entrypoint = f
		st.StartCommand = "python " + f
		why := "modul " + mod + " tidak ada"
		if len(mr.Setup) > 0 {
			why = "blok __main__ menjalankan " + strings.Join(mr.Setup, ", ") + " sebelum server start"
		}
		st.Evidence = append(st.Evidence, mr.File+" menjalankan server sendiri ("+why+") → start: python "+f)
		if mr.Port > 0 && mr.Port != st.Port {
			st.Port = mr.Port
			st.Evidence = append(st.Evidence, "Port "+strconv.Itoa(mr.Port)+" dibaca dari "+mr.File)
		}
		return
	}
	if cf.appFile != "" && isModule && !entryOK {
		newMod := strings.ReplaceAll(strings.TrimSuffix(rel(cf.appFile), ".py"), "/", ".") + ":" + cf.appVar
		st.StartCommand = strings.Replace(st.StartCommand, st.Entrypoint, newMod, 1)
		st.Evidence = append(st.Evidence, "Objek aplikasi ada di "+cf.appFile+" → modul "+newMod)
		st.Entrypoint = newMod
	}
}

// nodeEntry menentukan file JS yang benar-benar dijalankan. "main" di package.json
// sering menunjuk path yang tidak ada (mis. app.js padahal filenya src/app.js).
func nodeEntry(main string, has func(string) bool) string {
	main = strings.TrimPrefix(path.Clean(defaultStr(main, "index.js")), "./")
	if has(main) {
		return main
	}
	cands := []string{"src/" + main, "server/" + main}
	if path.Ext(main) == "" {
		cands = append(cands, main+".js", main+"/index.js")
	}
	cands = append(cands, "server.js", "app.js", "index.js", "src/server.js", "src/app.js", "src/index.js")
	for _, c := range cands {
		if has(c) {
			return c
		}
	}
	return ""
}
