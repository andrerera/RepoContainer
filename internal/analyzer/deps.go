package analyzer

import (
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"
)

// DepFile adalah hasil pembacaan satu file dependency/konfigurasi.
type DepFile struct {
	Path       string            `json:"path"`
	Kind       string            `json:"kind"`    // mis. "package.json", "requirements.txt"
	Runtime    string            `json:"runtime"` // node, python, go, java, php, ruby, rust, dotnet, "" (hint)
	Packages   []string          `json:"packages,omitempty"`
	Frameworks []string          `json:"frameworks,omitempty"`
	Info       map[string]string `json:"info,omitempty"`
	Excerpt    string            `json:"excerpt,omitempty"`

	raw string // isi lengkap requirements.txt (Excerpt dipotong 3000 byte), untuk membaca semua pin
}

// pinText: isi lengkap file jika tersedia, selain itu potongannya.
func (d DepFile) pinText() string {
	if d.raw != "" {
		return d.raw
	}
	return d.Excerpt
}

var submoduleKVRe = regexp.MustCompile(`^\s*(path|url)\s*=\s*(\S+)\s*$`)

// submodulePaths membaca submodule dari isi .gitmodules sebagai "path (url)".
func submodulePaths(content string) []string {
	var out []string
	p, u := "", ""
	flush := func() {
		if p != "" {
			if u != "" {
				p += " (" + u + ")"
			}
			out = append(out, p)
		}
		p, u = "", ""
	}
	for _, l := range strings.Split(content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "[submodule") {
			flush()
			continue
		}
		if m := submoduleKVRe.FindStringSubmatch(l); m != nil {
			if m[1] == "path" {
				p = strings.Trim(m[2], `"`)
			} else {
				u = strings.Trim(m[2], `"`)
			}
		}
	}
	flush()
	return out
}

// depKind mengenali file dependency berdasarkan nama file. Mengembalikan kind & runtime.
func depKind(p string) (kind, runtime string, ok bool) {
	base := path.Base(p)
	lower := strings.ToLower(base)
	switch lower {
	case "package.json":
		return "package.json", "node", true
	case "requirements.txt", "pipfile", "pyproject.toml", "setup.py", "environment.yml":
		return lower, "python", true
	case "go.mod":
		return "go.mod", "go", true
	case "pom.xml":
		return "pom.xml", "java", true
	case "build.gradle", "build.gradle.kts":
		return lower, "java", true
	case "composer.json":
		return "composer.json", "php", true
	case "gemfile":
		return "Gemfile", "ruby", true
	case "cargo.toml":
		return "Cargo.toml", "rust", true
	case "deno.json", "deno.jsonc":
		return lower, "deno", true
	case "schema.prisma":
		return "schema.prisma", "", true
	case ".nvmrc", ".node-version", ".python-version", "runtime.txt", ".ruby-version", ".tool-versions",
		"procfile", ".env.example", ".env.sample", "dockerfile", "docker-compose.yml", "docker-compose.yaml",
		"compose.yml", "compose.yaml", ".gitmodules":
		return lower, "", true
	}
	// Konfigurasi build frontend: menentukan folder output (mis. build.outDir di Vite).
	if strings.HasPrefix(lower, "vite.config.") || lower == "vue.config.js" || strings.HasPrefix(lower, "next.config.") {
		return "build-config", "", true
	}
	if strings.HasSuffix(lower, ".csproj") || strings.HasSuffix(lower, ".fsproj") {
		return "csproj", "dotnet", true
	}
	if strings.HasSuffix(lower, "requirements.txt") || (strings.HasPrefix(lower, "requirements") && strings.HasSuffix(lower, ".txt")) {
		return "requirements.txt", "python", true
	}
	return "", "", false
}

// frameworkHints memetakan nama package → nama framework yang ditampilkan.
var frameworkHints = map[string]map[string]string{
	"node": {
		"next": "Next.js", "nuxt": "Nuxt", "@nestjs/core": "NestJS", "express": "Express", "fastify": "Fastify",
		"koa": "Koa", "hono": "Hono", "react-scripts": "Create React App", "vite": "Vite", "@angular/core": "Angular",
		"vue": "Vue", "react": "React", "svelte": "Svelte", "@sveltejs/kit": "SvelteKit", "astro": "Astro",
		"@remix-run/node": "Remix", "@vue/cli-service": "Vue CLI", "prisma": "Prisma", "socket.io": "Socket.IO",
		"gatsby": "Gatsby",
	},
	"python": {
		"django": "Django", "flask": "Flask", "fastapi": "FastAPI", "streamlit": "Streamlit", "gradio": "Gradio",
		"uvicorn": "Uvicorn", "gunicorn": "Gunicorn", "celery": "Celery", "torch": "PyTorch", "tensorflow": "TensorFlow",
		"sqlalchemy": "SQLAlchemy", "djangorestframework": "Django REST Framework",
	},
	"go": {
		"github.com/gin-gonic/gin": "Gin", "github.com/labstack/echo/v4": "Echo", "github.com/gofiber/fiber/v2": "Fiber",
		"github.com/gofiber/fiber/v3": "Fiber", "github.com/go-chi/chi/v5": "Chi", "github.com/gorilla/mux": "Gorilla Mux",
		"gorm.io/gorm": "GORM",
	},
	"java": {
		"spring-boot-starter-web": "Spring Boot", "spring-boot-starter-webflux": "Spring Boot", "spring-boot-starter": "Spring Boot",
		"org.springframework.boot:spring-boot-starter-web": "Spring Boot", "org.springframework.boot:spring-boot-starter-webflux": "Spring Boot",
		"quarkus-core": "Quarkus", "micronaut-runtime": "Micronaut",
	},
	"php": {"laravel/framework": "Laravel", "symfony/framework-bundle": "Symfony", "slim/slim": "Slim", "codeigniter4/framework": "CodeIgniter"},
	"ruby": {"rails": "Rails", "sinatra": "Sinatra", "puma": "Puma"},
	"rust": {"axum": "Axum", "actix-web": "Actix Web", "rocket": "Rocket", "tokio": "Tokio"},
}

// serviceHints mendeteksi layanan pendukung (database/cache) dari nama package.
var serviceHints = []struct{ needle, service string }{
	{"psycopg", "postgres"}, {"asyncpg", "postgres"}, {"pg", "postgres"}, {"postgres", "postgres"}, {"lib/pq", "postgres"},
	{"jackc/pgx", "postgres"}, {"postgresql", "postgres"}, {"npgsql", "postgres"},
	{"mysql", "mysql"}, {"pymysql", "mysql"}, {"mysql2", "mysql"}, {"go-sql-driver/mysql", "mysql"}, {"mariadb", "mysql"},
	{"mongoose", "mongodb"}, {"mongodb", "mongodb"}, {"pymongo", "mongodb"}, {"mongo-driver", "mongodb"}, {"motor", "mongodb"},
	{"redis", "redis"}, {"ioredis", "redis"}, {"go-redis", "redis"}, {"bullmq", "redis"}, {"celery", "redis"},
}

func detectServices(pkgs []string) []string {
	set := map[string]bool{}
	for _, p := range pkgs {
		lp := strings.ToLower(p)
		for _, h := range serviceHints {
			if lp == h.needle || strings.Contains(lp, h.needle) && len(h.needle) > 3 {
				set[h.service] = true
			}
		}
	}
	return sortedKeys(set)
}

func frameworksFor(runtime string, pkgs []string) []string {
	hints := frameworkHints[runtime]
	set := map[string]bool{}
	for _, p := range pkgs {
		if f, ok := hints[strings.ToLower(p)]; ok {
			set[f] = true
		}
	}
	return sortedKeys(set)
}

var outDirRe = regexp.MustCompile("(?m)^[^/\\n]*\\b(?:outDir|outputDir)\\s*:\\s*[\"'`]([^\"'`\\n]+)[\"'`]")

// buildOutDir membaca folder output dari vite.config.* (build.outDir) atau
// vue.config.js (outputDir). Hanya nilai string literal yang dikenali; baris
// yang dikomentari (// ...) diabaikan.
func buildOutDir(content string) string {
	m := outDirRe.FindStringSubmatch(content)
	if m == nil {
		return ""
	}
	out := path.Clean(strings.TrimSpace(m[1]))
	if out == "." || out == "" || path.IsAbs(out) {
		return ""
	}
	return out
}

var (
	nextBasePathRe = regexp.MustCompile(`(?m)^[^/\n]*\b(?:basePath|assetPrefix)\s*:\s*([^,\n}]+)`)
	viteBaseRe     = regexp.MustCompile(`(?m)^[^/\n]*\b(?:base|publicPath)\s*:\s*([^,\n}]+)`)
	nextExportRe   = regexp.MustCompile(`(?m)^[^/\n]*\boutput\s*:\s*["'` + "`" + `]export["'` + "`" + `]`)
	pathLitRe      = regexp.MustCompile("[\"'`](/[^\"'`\\s]*)[\"'`]")
	envNameRe      = regexp.MustCompile(`(?:process\.env\.|import\.meta\.env\.)([A-Z_][A-Z0-9_]*)`)
)

// buildBasePath membaca sub-path tempat situs disajikan (mis. GitHub Pages
// "/nama-repo"): basePath/assetPrefix di next.config, base di vite.config, publicPath
// di vue.config. Nilai berupa ekspresi (isProd ? "/repo" : "") diambil literal path
// pertamanya. env: nama env yang ikut menentukan nilainya. export: Next output "export".
func buildBasePath(file, content string) (basePath, env string, export bool) {
	re := viteBaseRe
	if strings.HasPrefix(strings.ToLower(file), "next.config.") {
		re = nextBasePathRe
		export = nextExportRe.MatchString(content)
	}
	for _, m := range re.FindAllStringSubmatch(content, -1) {
		expr := m[1]
		for _, e := range envNameRe.FindAllStringSubmatch(expr, -1) {
			// NODE_ENV/MODE hanya memilih mode build (production), bukan nilai path-nya.
			if env == "" && e[1] != "NODE_ENV" && e[1] != "MODE" && e[1] != "PROD" && e[1] != "DEV" {
				env = e[1]
			}
		}
		if lit := pathLitRe.FindStringSubmatch(expr); lit != nil {
			if p := cleanBasePath(lit[1]); p != "" {
				return p, env, export
			}
		}
	}
	return "", env, export
}

// cleanBasePath menormalkan "/repo/" → "/repo"; "/" dan "./" berarti root (kosong).
func cleanBasePath(p string) string {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return ""
	}
	p = strings.TrimRight(path.Clean(p), "/")
	if p == "" || p == "/" {
		return ""
	}
	return p
}

// homepageBasePath: "homepage" package.json (Create React App) → sub-path situs.
func homepageBasePath(home string) string {
	home = strings.TrimSpace(home)
	if i := strings.Index(home, "://"); i >= 0 {
		rest := home[i+3:]
		j := strings.Index(rest, "/")
		if j < 0 {
			return ""
		}
		home = rest[j:]
	}
	return cleanBasePath(home)
}

// parseDep mengurai isi file dependency sesuai jenisnya.
func parseDep(d *DepFile, content string) {
	d.Info = map[string]string{}
	switch d.Kind {
	case "package.json":
		parsePackageJSON(d, content)
	case "requirements.txt":
		d.Packages = parseRequirements(content)
		d.raw = content
	case "pipfile":
		d.Packages = tomlSectionKeys(content, "packages")
	case "pyproject.toml":
		parsePyproject(d, content)
	case "setup.py":
		d.Packages = quotedNames(between(content, "install_requires", "]"))
	case "go.mod":
		parseGoMod(d, content)
	case "pom.xml":
		parsePom(d, content)
	case "build.gradle", "build.gradle.kts":
		parseGradle(d, content)
	case "composer.json":
		parseComposer(d, content)
	case "Gemfile":
		parseGemfile(d, content)
	case "Cargo.toml":
		d.Packages = tomlSectionKeys(content, "dependencies")
		if m := regexp.MustCompile(`(?m)^\s*name\s*=\s*"([^"]+)"`).FindStringSubmatch(content); m != nil {
			d.Info["packageName"] = m[1]
		}
	case "csproj":
		if m := regexp.MustCompile(`<TargetFrameworks?>([^<;]+)`).FindStringSubmatch(content); m != nil {
			d.Info["targetFramework"] = strings.TrimSpace(m[1])
		}
		if strings.Contains(content, "Microsoft.NET.Sdk.Web") {
			d.Info["web"] = "true"
		}
		for _, m := range regexp.MustCompile(`PackageReference\s+Include="([^"]+)"`).FindAllStringSubmatch(content, -1) {
			d.Packages = append(d.Packages, m[1])
		}
	case "schema.prisma":
		if m := regexp.MustCompile(`provider\s*=\s*"(postgresql|postgres|mysql|mongodb|sqlite|sqlserver|cockroachdb)"`).FindStringSubmatch(content); m != nil {
			d.Info["dbProvider"] = m[1]
		}
	case ".nvmrc", ".node-version", ".python-version", ".ruby-version":
		d.Info["version"] = strings.TrimPrefix(strings.TrimSpace(firstLine(content)), "v")
	case "runtime.txt":
		d.Info["version"] = strings.TrimPrefix(strings.TrimSpace(firstLine(content)), "python-")
	case ".env.example", ".env.sample":
		if m := regexp.MustCompile(`(?m)^\s*PORT\s*=\s*(\d+)`).FindStringSubmatch(content); m != nil {
			d.Info["port"] = m[1]
		}
	case "build-config":
		if out := buildOutDir(content); out != "" {
			d.Info["outDir"] = out
		}
		bp, env, export := buildBasePath(path.Base(d.Path), content)
		if bp != "" {
			d.Info["basePath"] = bp
		}
		if env != "" {
			d.Info["basePathEnv"] = env
		}
		if export {
			d.Info["staticExport"] = "true"
		}
	case ".gitmodules":
		if paths := submodulePaths(content); len(paths) > 0 {
			d.Info["paths"] = strings.Join(paths, ",")
		}
	}
	if d.Runtime != "" {
		d.Frameworks = frameworksFor(d.Runtime, d.Packages)
	}
	if len(d.Packages) > 80 {
		d.Packages = d.Packages[:80]
	}
}

func parsePackageJSON(d *DepFile, content string) {
	var pj struct {
		Name            string            `json:"name"`
		Main            string            `json:"main"`
		Homepage        string            `json:"homepage"`
		Type            string            `json:"type"`
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
		Engines         map[string]string `json:"engines"`
		PackageManager  string            `json:"packageManager"`
		Workspaces      json.RawMessage   `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(content), &pj); err != nil {
		d.Info["parseError"] = err.Error()
		return
	}
	d.Info["name"] = pj.Name
	if pj.Main != "" {
		d.Info["main"] = pj.Main
	}
	if bp := homepageBasePath(pj.Homepage); bp != "" {
		d.Info["homepageBasePath"] = bp
	}
	if v := pj.Engines["node"]; v != "" {
		d.Info["engineNode"] = v
	}
	if pj.PackageManager != "" {
		d.Info["packageManager"] = pj.PackageManager
	}
	if len(pj.Workspaces) > 0 {
		d.Info["workspaces"] = "true"
	}
	for _, s := range []string{"build", "start", "dev", "serve", "preview"} {
		if v, ok := pj.Scripts[s]; ok {
			d.Info["script:"+s] = v
		}
	}
	for k := range pj.Dependencies {
		d.Packages = append(d.Packages, k)
	}
	sort.Strings(d.Packages)
	var dev []string
	for k := range pj.DevDependencies {
		dev = append(dev, k)
	}
	sort.Strings(dev)
	// Jika script start memanggil tool dari devDependencies (mis. nx, ts-node, nodemon),
	// devDependencies tidak boleh dibuang di image produksi.
	if start := strings.Fields(pj.Scripts["start"]); len(start) > 0 {
		tool := start[0]
		if tool == "npx" && len(start) > 1 {
			tool = start[1]
		}
		for _, k := range dev {
			if k == tool || strings.HasSuffix(k, "/"+tool) {
				d.Info["startNeedsDevDeps"] = "true"
				d.Info["startTool"] = tool
			}
		}
	}
	d.Packages = append(d.Packages, dev...)
}

var reqName = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._\-]*)`)

func parseRequirements(content string) []string {
	var out []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		if m := reqName.FindStringSubmatch(line); m != nil {
			out = append(out, strings.ToLower(m[1]))
		}
	}
	return out
}

func parsePyproject(d *DepFile, content string) {
	if m := regexp.MustCompile(`requires-python\s*=\s*"([^"]+)"`).FindStringSubmatch(content); m != nil {
		d.Info["requiresPython"] = m[1]
	}
	if strings.Contains(content, "[tool.poetry") {
		d.Info["tool"] = "poetry"
		pk := tomlSectionKeys(content, "tool.poetry.dependencies")
		for _, p := range pk {
			if p != "python" {
				d.Packages = append(d.Packages, strings.ToLower(p))
			}
		}
	}
	if strings.Contains(content, "[tool.uv") {
		d.Info["tool"] = "uv"
	}
	if strings.Contains(content, "[tool.uv.workspace]") {
		d.Info["workspace"] = "true"
	}
	// PEP 621: dependencies = [ "fastapi>=0.1", "uvicorn[standard]", ... ]
	if m := pep621Deps.FindStringSubmatch(content); m != nil {
		for _, n := range quotedNames(m[1]) {
			d.Packages = append(d.Packages, strings.ToLower(n))
		}
	}
}

func parseGoMod(d *DepFile, content string) {
	if m := regexp.MustCompile(`(?m)^module\s+(\S+)`).FindStringSubmatch(content); m != nil {
		d.Info["module"] = m[1]
	}
	if m := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`).FindStringSubmatch(content); m != nil {
		d.Info["goVersion"] = m[1]
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*(?:require\s+)?([a-z0-9.\-]+\.[a-z]+/[^\s]+)\s+v[0-9]`).FindAllStringSubmatch(content, -1) {
		d.Packages = append(d.Packages, m[1])
	}
}

func parsePom(d *DepFile, content string) {
	for _, re := range []string{`<java\.version>\s*([\d.]+)`, `<maven\.compiler\.release>\s*([\d.]+)`, `<maven\.compiler\.source>\s*([\d.]+)`, `<release>\s*([\d.]+)`} {
		if m := regexp.MustCompile(re).FindStringSubmatch(content); m != nil {
			d.Info["javaVersion"] = strings.TrimPrefix(m[1], "1.")
			break
		}
	}
	if m := regexp.MustCompile(`<packaging>\s*(\w+)`).FindStringSubmatch(content); m != nil {
		d.Info["packaging"] = m[1]
	}
	if m := regexp.MustCompile(`(?s)</parent>.*?<artifactId>\s*([^<\s]+)`).FindStringSubmatch(content); m != nil {
		d.Info["artifactId"] = m[1]
	}
	for _, m := range regexp.MustCompile(`<artifactId>\s*([^<\s]+)`).FindAllStringSubmatch(content, -1) {
		d.Packages = append(d.Packages, m[1])
	}
	if strings.Contains(content, "spring-boot") {
		d.Info["springBoot"] = "true"
	}
}

func parseGradle(d *DepFile, content string) {
	for _, re := range []string{`JavaLanguageVersion\.of\((\d+)\)`, `JavaVersion\.VERSION_(\d+)`, `sourceCompatibility\s*=\s*['"]?(\d+)`, `jvmToolchain\((\d+)\)`} {
		if m := regexp.MustCompile(re).FindStringSubmatch(content); m != nil {
			d.Info["javaVersion"] = m[1]
			break
		}
	}
	if strings.Contains(content, "org.springframework.boot") {
		d.Info["springBoot"] = "true"
	}
	if strings.Contains(content, "kotlin") {
		d.Info["kotlin"] = "true"
	}
	for _, m := range regexp.MustCompile(`['"]([\w.\-]+):([\w.\-]+)(?::[^'"]*)?['"]`).FindAllStringSubmatch(content, -1) {
		d.Packages = append(d.Packages, m[1]+":"+m[2])
	}
}

func parseComposer(d *DepFile, content string) {
	var cj struct {
		Require map[string]string `json:"require"`
	}
	if err := json.Unmarshal([]byte(content), &cj); err != nil {
		d.Info["parseError"] = err.Error()
		return
	}
	for k, v := range cj.Require {
		if k == "php" {
			d.Info["phpConstraint"] = v
			continue
		}
		d.Packages = append(d.Packages, k)
	}
	sort.Strings(d.Packages)
}

func parseGemfile(d *DepFile, content string) {
	for _, m := range regexp.MustCompile(`(?m)^\s*gem\s+['"]([^'"]+)['"]`).FindAllStringSubmatch(content, -1) {
		d.Packages = append(d.Packages, m[1])
	}
	if m := regexp.MustCompile(`(?m)^\s*ruby\s+['"]([\d.]+)`).FindStringSubmatch(content); m != nil {
		d.Info["rubyVersion"] = m[1]
	}
}

// ---------- helper parsing teks ----------

// tomlSectionKeys mengambil key di dalam satu section TOML, mis. [dependencies].
func tomlSectionKeys(content, section string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			in = t == "["+section+"]"
			continue
		}
		if !in || t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if k, _, ok := strings.Cut(t, "="); ok {
			out = append(out, strings.Trim(strings.TrimSpace(k), `"'`))
		}
	}
	return out
}

var quotedName = regexp.MustCompile(`["']([A-Za-z0-9][A-Za-z0-9._\-]*)`)

// pep621Deps menangkap isi array dependencies sampai "]" penutup di awal baris
// (atau di baris yang sama untuk array satu baris).
var pep621Deps = regexp.MustCompile(`(?ms)^dependencies\s*=\s*\[(.*?)(?:^\s*\]|\]\s*$)`)

func quotedNames(s string) []string {
	var out []string
	for _, m := range quotedName.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// between mengembalikan teks setelah marker sampai end pertama.
func between(s, marker, end string) string {
	i := strings.Index(s, marker)
	if i < 0 {
		return ""
	}
	rest := s[i+len(marker):]
	if j := strings.Index(rest, end); j >= 0 {
		return rest[:j]
	}
	return rest
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
