package generator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/llm"
)

func sample(st analyzer.Stack) *analyzer.Analysis {
	return &analyzer.Analysis{Repo: analyzer.RepoInfo{Name: "My App", FullName: "me/my-app"}, Stack: st}
}

func TestRuleBasedAllRuntimes(t *testing.T) {
	stacks := []analyzer.Stack{
		{Runtime: "node", Version: "22", PackageManager: "npm", StartCommand: "npm run start", Port: 3000, Info: map[string]string{"lockfile": "true"}},
		{Runtime: "node", Version: "22", PackageManager: "pnpm", BuildCommand: "pnpm run build", StaticSite: true, OutputDir: "dist", Port: 80, Info: map[string]string{}},
		{Runtime: "python", Version: "3.12", PackageManager: "pip", StartCommand: "uvicorn main:app --host 0.0.0.0 --port 8000", Port: 8000, Info: map[string]string{"requirements": "requirements.txt"}, Services: []string{"postgres", "redis"}},
		{Runtime: "go", Version: "1.22", Entrypoint: "./cmd/api", Port: 8080, Info: map[string]string{}},
		{Runtime: "java", Version: "21", BuildTool: "maven", Port: 8080, Info: map[string]string{"wrapper": "false"}},
		{Runtime: "java", Version: "17", BuildTool: "gradle", Port: 8080, Info: map[string]string{"wrapper": "true"}},
		{Runtime: "php", Version: "8.3", Frameworks: []string{"Laravel"}, Port: 80, Info: map[string]string{}},
		{Runtime: "ruby", Version: "3.3", Frameworks: []string{"Rails"}, StartCommand: "bundle exec rails server -b 0.0.0.0 -p 3000", Port: 3000, Info: map[string]string{}},
		{Runtime: "rust", Version: "1", Entrypoint: "myapp", Port: 8080, Info: map[string]string{}},
		{Runtime: "dotnet", Version: "8.0", Entrypoint: "Api.csproj", Frameworks: []string{"ASP.NET Core"}, Port: 8080, Info: map[string]string{}},
		{Runtime: "static", StaticSite: true, Port: 80, Info: map[string]string{}},
		{Runtime: "", Info: map[string]string{}},
	}
	for _, st := range stacks {
		res := RuleBased(sample(st))
		df := res.Files[0]
		if df.Path != "Dockerfile" || !strings.Contains(df.Content, "FROM ") {
			t.Errorf("%s: Dockerfile tidak valid:\n%s", st.Runtime, df.Content)
		}
		if strings.Contains(df.Content, "%!") {
			t.Errorf("%s: format string rusak:\n%s", st.Runtime, df.Content)
		}
		if st.Runtime != "" {
			if lint := Lint(res.Files, []analyzer.Stack{st}); len(lint) > 0 {
				t.Errorf("%s: lint gagal: %v", st.Runtime, lint)
			}
		}
	}
}

func TestComposeServices(t *testing.T) {
	a := sample(analyzer.Stack{Runtime: "python", Version: "3.12", Port: 8000, AppDir: "backend",
		Services: []string{"redis", "postgres"}, Info: map[string]string{}})
	res := RuleBased(a)
	var compose string
	for _, f := range res.Files {
		if f.Path == "docker-compose.yml" {
			compose = f.Content
		}
	}
	for _, want := range []string{"context: ./backend", "postgres:16-alpine", "redis:7-alpine", "DATABASE_URL", "pgdata:"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose tidak berisi %q:\n%s", want, compose)
		}
	}
	if res.Files[0].Path != "backend/Dockerfile" {
		t.Errorf("Dockerfile harus di backend/, dapat %s", res.Files[0].Path)
	}
}

func TestMonorepoCompose(t *testing.T) {
	a := sample(analyzer.Stack{})
	a.Components = []analyzer.Stack{
		{Name: "backend", AppDir: "backend", Runtime: "python", Version: "3.12", Port: 8000, StartCommand: "uvicorn app.main:app", Services: []string{"postgres"}, Info: map[string]string{}},
		{Name: "frontend", AppDir: "frontend", Runtime: "node", Version: "22", PackageManager: "npm", BuildCommand: "npm run build", StaticSite: true, OutputDir: "dist", Port: 80, Info: map[string]string{}},
		{Name: "admin", AppDir: "admin", Runtime: "node", Version: "22", PackageManager: "npm", BuildCommand: "npm run build", StaticSite: true, OutputDir: "dist", Port: 80, Info: map[string]string{}},
	}
	res := RuleBased(a)
	paths := map[string]string{}
	for _, f := range res.Files {
		paths[f.Path] = f.Content
	}
	for _, p := range []string{"backend/Dockerfile", "frontend/Dockerfile", "frontend/nginx.conf", "admin/Dockerfile", "docker-compose.yml"} {
		if _, ok := paths[p]; !ok {
			t.Errorf("file %s tidak dibuat; ada: %v", p, paths)
		}
	}
	c := paths["docker-compose.yml"]
	for _, want := range []string{"  backend:", "  frontend:", "  admin:", `"8000:8000"`, `"8080:80"`, `"8081:80"`, "  postgres:"} {
		if !strings.Contains(c, want) {
			t.Errorf("compose tidak berisi %q:\n%s", want, c)
		}
	}
	if lint := Lint(res.Files, a.Components); len(lint) > 0 {
		t.Errorf("lint gagal: %v", lint)
	}
}

func TestStaticOutputOutsideAppDir(t *testing.T) {
	cases := map[string]string{"": "/app/dist", "dist": "/app/dist", "build": "/app/build", "../backend/app/frontend": "/backend/app/frontend"}
	for in, want := range cases {
		if got := buildOutputPath(in); got != want {
			t.Errorf("buildOutputPath(%q) = %q, want %q", in, got, want)
		}
	}
	df := nodeStatic(analyzer.Stack{Version: "22", PackageManager: "npm", BuildCommand: "npm run build", OutputDir: "../backend/app/frontend", Info: map[string]string{}})
	if !strings.Contains(df, "COPY --from=build /backend/app/frontend /usr/share/nginx/html") {
		t.Fatalf("COPY output salah:\n%s", df)
	}
}

func TestPHPComposerPlatformPinned(t *testing.T) {
	df := php(analyzer.Stack{Version: "8.3", Frameworks: []string{"Laravel"}, Port: 80, Info: map[string]string{}})
	for _, want := range []string{"composer config platform.php 8.3.99", "--ignore-platform-req=ext-*", "FROM php:8.3-apache"} {
		if !strings.Contains(df, want) {
			t.Fatalf("Dockerfile PHP tidak memuat %q:\n%s", want, df)
		}
	}
	if strings.Contains(df, "--ignore-platform-reqs") {
		t.Fatalf("--ignore-platform-reqs mengabaikan versi PHP runtime:\n%s", df)
	}
}

func TestCmdExecForm(t *testing.T) {
	if got := cmd("npm run start"); got != `CMD ["npm", "run", "start"]` {
		t.Errorf("dapat %s", got)
	}
	if got := cmd("a && b"); !strings.HasPrefix(got, `CMD ["sh", "-c",`) {
		t.Errorf("dapat %s", got)
	}
}

func TestSanitize(t *testing.T) {
	files, err := sanitize([]File{
		{Path: "../etc/passwd", Content: "x"},
		{Path: "/abs", Content: "x"},
		{Path: "./Dockerfile", Content: "FROM alpine:3.20\n"},
		{Path: "Dockerfile", Content: "FROM dup:1\n"},
	})
	if err != nil || len(files) != 1 || files[0].Path != "Dockerfile" {
		t.Fatalf("sanitize salah: %v %+v", err, files)
	}
	if _, err := sanitize([]File{{Path: "README.md", Content: "hi"}}); err == nil {
		t.Fatal("harus error tanpa Dockerfile")
	}
}

func TestGenerateRequiresAI(t *testing.T) {
	g := New(nil)
	if g.Available() {
		t.Fatal("tanpa provider, AI tidak boleh tersedia")
	}
	_, err := g.Generate(context.Background(), sample(analyzer.Stack{Runtime: "go", Version: "1.22", Entrypoint: ".", Port: 8080, Info: map[string]string{}}), Options{})
	if !errors.Is(err, ErrNoAI) {
		t.Fatalf("tanpa AI harus ErrNoAI (bukan fallback rule-based), dapat %v", err)
	}
}

func TestHideProvider(t *testing.T) {
	p := llm.Provider{ID: "deepseek", Label: "DeepSeek", BaseURL: "https://ai.example.com/v1", Model: "contoh-model:varian"}
	got := hideProvider("DeepSeek mengembalikan HTTP 400: model contoh-model:varian tidak ditemukan di https://ai.example.com/v1", p)
	for _, leak := range []string{"DeepSeek", "deepseek", "varian", "example.com"} {
		if strings.Contains(got, leak) {
			t.Fatalf("pesan masih membocorkan %q: %s", leak, got)
		}
	}
}

func TestStripFences(t *testing.T) {
	if got := stripFences("```json\n{\"a\":1}\n```"); got != `{"a":1}` {
		t.Errorf("dapat %q", got)
	}
}
