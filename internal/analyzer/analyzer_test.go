package analyzer

import (
	"strings"
	"testing"

	"repocontainer/internal/repo"
)

// build membuat Analysis sintetis dari daftar file + isi file dependency (tanpa jaringan).
func build(t *testing.T, paths []string, contents map[string]string) *Analysis {
	t.Helper()
	files := map[string]bool{}
	langs := map[string]*LangStat{}
	a := &Analysis{}
	var entries []repo.Entry
	for _, p := range paths {
		files[p] = true
		entries = append(entries, repo.Entry{Path: p, Type: "blob", Size: 100})
		if li, ok := langOf(p); ok {
			if langs[li.Name] == nil {
				langs[li.Name] = &LangStat{Name: li.Name, Programming: li.Programming}
			}
			langs[li.Name].Files++
			langs[li.Name].Bytes += 100
		}
		if kind, rt, ok := depKind(p); ok {
			d := DepFile{Path: p, Kind: kind, Runtime: rt}
			parseDep(&d, contents[p])
			a.DependencyFiles = append(a.DependencyFiles, d)
		}
	}
	a.Languages, a.PrimaryLanguage = summarizeLanguages(langs, true)
	a.Stack, a.Components = inferStacks(a, files)
	a.Tree = renderTree(entries)
	return a
}

func TestNodeExpress(t *testing.T) {
	a := build(t, []string{"package.json", "package-lock.json", "src/index.js", "src/app.js"}, map[string]string{
		"package.json": `{"name":"api","scripts":{"start":"node src/index.js"},"dependencies":{"express":"^4","pg":"^8"},"engines":{"node":">=20"}}`,
	})
	s := a.Stack
	if s.Runtime != "node" || s.Version != "20" || s.PackageManager != "npm" || s.Port != 3000 {
		t.Fatalf("stack salah: %+v", s)
	}
	if s.StartCommand != "npm run start" || !has(s.Frameworks, "Express") || !has(s.Services, "postgres") {
		t.Fatalf("stack salah: %+v", s)
	}
}

func TestStartNeedsDevDeps(t *testing.T) {
	a := build(t, []string{"package.json", "src/main.ts"}, map[string]string{
		"package.json": `{"scripts":{"start":"nx serve","build":"nx build"},"dependencies":{"express":"4"},"devDependencies":{"nx":"19"}}`,
	})
	if a.Stack.Info["keepDevDeps"] != "true" {
		t.Fatalf("keepDevDeps harus true: %+v", a.Stack)
	}
}

func TestPrismaSchema(t *testing.T) {
	a := build(t, []string{"package.json", "src/prisma/schema.prisma", "src/main.ts"}, map[string]string{
		"package.json":             `{"scripts":{"start":"node dist/main.js"},"dependencies":{"@prisma/client":"5","express":"4"},"devDependencies":{"prisma":"5"}}`,
		"src/prisma/schema.prisma": "generator client {\n  provider = \"prisma-client-js\"\n}\ndatasource db {\n  provider = \"postgresql\"\n  url = env(\"DATABASE_URL\")\n}\n",
	})
	if a.Stack.Info["prismaSchema"] != "src/prisma/schema.prisma" || !has(a.Stack.Services, "postgres") {
		t.Fatalf("prisma tidak terdeteksi: %+v", a.Stack)
	}
}

func TestViteStatic(t *testing.T) {
	a := build(t, []string{"package.json", "pnpm-lock.yaml", "src/main.tsx", "index.html"}, map[string]string{
		"package.json": `{"name":"web","scripts":{"build":"vite build"},"dependencies":{"react":"18"},"devDependencies":{"vite":"5"}}`,
	})
	s := a.Stack
	if !s.StaticSite || s.OutputDir != "dist" || s.PackageManager != "pnpm" || s.Port != 80 {
		t.Fatalf("stack salah: %+v", s)
	}
}

func TestViteOutDirFromConfig(t *testing.T) {
	// Pola full-stack-fastapi-template: build frontend ditulis ke dalam folder backend.
	a := build(t, []string{
		"package.json", "bun.lock",
		"frontend/package.json", "frontend/vite.config.ts", "frontend/src/main.tsx", "frontend/index.html",
		"backend/pyproject.toml", "backend/app/main.py",
	}, map[string]string{
		"package.json":           `{"private":true,"workspaces":["frontend"]}`,
		"frontend/package.json":  `{"name":"frontend","scripts":{"build":"tsc && vite build"},"dependencies":{"react":"19"},"devDependencies":{"vite":"8"}}`,
		"frontend/vite.config.ts": "export default defineConfig({\n  build: {\n    outDir: \"../backend/app/frontend\",\n    emptyOutDir: true,\n  },\n})\n",
		"backend/pyproject.toml": "[project]\nname = \"app\"\ndependencies = [\"fastapi[standard]>=0.115\"]\n",
	})
	var fe *Stack
	for i := range a.Components {
		if a.Components[i].AppDir == "frontend" {
			fe = &a.Components[i]
		}
	}
	if fe == nil {
		t.Fatalf("komponen frontend tidak ditemukan: %+v", a.Components)
	}
	if fe.OutputDir != "../backend/app/frontend" || fe.Info["outDirOutside"] != "backend/app/frontend" {
		t.Fatalf("outDir salah: %q / %q", fe.OutputDir, fe.Info["outDirOutside"])
	}
}

func TestGoListen(t *testing.T) {
	cases := []struct {
		src  string
		host string
		port int
	}{
		{"func main() {\n\tr := setupRouter()\n\t_ = r.Run(\":3333\")\n}", "", 3333},
		{"log.Fatal(http.ListenAndServe(\"0.0.0.0:8081\", nil))", "0.0.0.0", 8081},
		{"srv := &http.Server{\n\tAddr: \":9000\",\n}", "", 9000},
		{"app.Listen(\"localhost:3000\")", "localhost", 3000},
		{"// r.Run(\":1111\")\nr.Run(\":2222\")", "", 2222},
		{"r.Run()", "", 0},
	}
	for _, c := range cases {
		host, port, ok := goListen(c.src)
		if port != c.port || host != c.host || ok != (c.port != 0) {
			t.Errorf("goListen(%q) = %q,%d,%v; want %q,%d", c.src, host, port, ok, c.host, c.port)
		}
	}
}

func TestGoManyMains(t *testing.T) {
	a := build(t, []string{"go.mod", "basic/main.go", "cookie/main.go", "cors/main.go"}, map[string]string{
		"go.mod": "module example.com/x\n\ngo 1.23\n\nrequire github.com/gin-gonic/gin v1.10.0\n",
	})
	if a.Stack.Entrypoint != "./basic" || a.Stack.Info["goMains"] != "3" {
		t.Fatalf("entry=%q mains=%q", a.Stack.Entrypoint, a.Stack.Info["goMains"])
	}
}

func TestSubmodulePaths(t *testing.T) {
	c := "[submodule \"realworld\"]\n\tpath = realworld\n\turl = https://github.com/realworld-apps/realworld\n[submodule \"x\"]\n\tpath = vendor/x\n"
	got := strings.Join(submodulePaths(c), "|")
	if got != "realworld (https://github.com/realworld-apps/realworld)|vendor/x" {
		t.Fatalf("submodulePaths = %q", got)
	}
	if k, _, ok := depKind(".gitmodules"); !ok || k != ".gitmodules" {
		t.Fatal(".gitmodules harus dibaca analyzer")
	}
}

func TestBuildOutDir(t *testing.T) {
	cases := map[string]string{
		`build: { outDir: 'build-out' }`:                    "build-out",
		"build: {\n  outDir: `../server/public/`,\n}":       "../server/public",
		`module.exports = { outputDir: "www" }`:             "www",
		"build: {\n  // outDir: \"lama\",\n}":                "",
		`build: { outDir: path.resolve(__dirname, "x") }`:   "",
		`build: { outDir: "/abs/path" }`:                    "",
		`build: { sourcemap: true }`:                        "",
	}
	for in, want := range cases {
		if got := buildOutDir(in); got != want {
			t.Errorf("buildOutDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDjangoSubdir(t *testing.T) {
	a := build(t, []string{
		"README.md", "backend/requirements.txt", "backend/manage.py", "backend/mysite/wsgi.py",
		"backend/mysite/settings.py", "backend/blog/views.py", ".python-version",
	}, map[string]string{
		"backend/requirements.txt": "Django==5.0\npsycopg2-binary>=2.9\n# komentar\n",
		".python-version":          "3.11.6\n",
	})
	s := a.Stack
	if s.Runtime != "python" || s.AppDir != "backend" || s.Version != "3.11" {
		t.Fatalf("stack salah: %+v", s)
	}
	if s.Entrypoint != "mysite.wsgi" || s.Port != 8000 || !has(s.ExtraPackages, "gunicorn") || !has(s.Services, "postgres") {
		t.Fatalf("stack salah: %+v", s)
	}
}

func TestGoCmd(t *testing.T) {
	a := build(t, []string{"go.mod", "go.sum", "cmd/server/main.go", "internal/x/x.go"}, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.22.4\n\nrequire (\n\tgithub.com/gin-gonic/gin v1.10.0\n\tgithub.com/redis/go-redis/v9 v9.5.1\n)\n",
	})
	s := a.Stack
	if s.Runtime != "go" || s.Version != "1.22" || s.Entrypoint != "./cmd/server" || !has(s.Frameworks, "Gin") || !has(s.Services, "redis") {
		t.Fatalf("stack salah: %+v", s)
	}
}

func TestPythonBeatsToolingPackageJSON(t *testing.T) {
	paths := []string{"package.json", "pyproject.toml", "app/main.py", "app/api.py", "app/db.py", "app/models.py"}
	a := build(t, paths, map[string]string{
		"package.json":   `{"devDependencies":{"prettier":"3"}}`,
		"pyproject.toml": "[project]\nname = \"x\"\nrequires-python = \">=3.10\"\ndependencies = [\n  \"fastapi>=0.110\",\n  \"uvicorn[standard]\",\n]\n",
	})
	s := a.Stack
	if s.Runtime != "python" || !has(s.Frameworks, "FastAPI") || s.Entrypoint != "app.main:app" {
		t.Fatalf("stack salah: %+v", s)
	}
}

func TestMonorepoComponents(t *testing.T) {
	a := build(t, []string{
		"package.json", "pyproject.toml",
		"backend/pyproject.toml", "backend/app/main.py", "backend/app/api.py",
		"frontend/package.json", "frontend/src/main.tsx", "frontend/src/App.tsx",
		"packages/ui/package.json", "scripts/package.json",
	}, map[string]string{
		"package.json":             `{"name":"root","workspaces":["frontend"]}`,
		"pyproject.toml":           "[tool.uv.workspace]\nmembers = [\"backend\"]\n",
		"backend/pyproject.toml":   "[project]\nname = \"app\"\ndependencies = [\n  \"fastapi[standard]<1.0.0,>=0.114.2\",\n  \"psycopg[binary]\",\n]\n[tool.uv]\n",
		"frontend/package.json":    `{"name":"frontend","scripts":{"build":"vite build"},"dependencies":{"react":"19"},"devDependencies":{"vite":"6"}}`,
		"packages/ui/package.json": `{"name":"ui","dependencies":{"react":"19"}}`,
		"scripts/package.json":     `{"scripts":{"start":"node x.js"}}`,
	})
	if len(a.Components) != 2 {
		t.Fatalf("diharapkan 2 komponen, dapat %d: %+v", len(a.Components), a.Components)
	}
	be, fe := a.Components[0], a.Components[1]
	if be.AppDir != "backend" || be.Runtime != "python" || be.Entrypoint != "app.main:app" || be.PackageManager != "uv" || !has(be.Services, "postgres") {
		t.Fatalf("backend salah: %+v", be)
	}
	if fe.AppDir != "frontend" || !fe.StaticSite {
		t.Fatalf("frontend salah: %+v", fe)
	}
	if a.Stack.AppDir == "" {
		t.Fatalf("stack utama tidak boleh root workspace: %+v", a.Stack)
	}
}

func TestMavenPreferredOverGradle(t *testing.T) {
	a := build(t, []string{"pom.xml", "build.gradle", "mvnw", "src/main/java/App.java"}, map[string]string{
		"pom.xml":      "<project><properties><java.version>17</java.version></properties><dependencies><dependency><artifactId>spring-boot-starter-web</artifactId></dependency></dependencies></project>",
		"build.gradle": "plugins { id 'org.springframework.boot' }",
	})
	if a.Stack.BuildTool != "maven" || a.Stack.Info["wrapper"] != "true" || a.Stack.Version != "17" || !has(a.Stack.Frameworks, "Spring Boot") {
		t.Fatalf("stack salah: %+v", a.Stack)
	}
}

func TestStaticHTML(t *testing.T) {
	a := build(t, []string{"index.html", "style.css", "script.js"}, nil)
	if a.Stack.Runtime != "static" {
		t.Fatalf("diharapkan static, dapat %+v", a.Stack)
	}
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
