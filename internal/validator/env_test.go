package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"repocontainer/internal/generator"
)

func TestCollectAndFillEnv(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env.example"), []byte("# contoh\nPROJECT_NAME=Demo\nSECRET_KEY=\nDEBUG=true # komentar\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("export PROJECT_NAME=\"Full Stack\"\nDATABASE_URL='postgresql://u:p@localhost/app'\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "backend"), 0o755)
	os.WriteFile(filepath.Join(dir, "backend", ".env.example"), []byte("API_TOKEN=\n"), 0o644)

	env := collectEnv(dir, "backend")
	if env["PROJECT_NAME"] != "Full Stack" || env["DEBUG"] != "true" || env["DATABASE_URL"] != "postgresql://u:p@localhost/app" {
		t.Fatalf("env salah: %v", env)
	}
	filled := fillEnv(env, []string{"FIRST_SUPERUSER"})
	if strings.Join(filled, ",") != "API_TOKEN,FIRST_SUPERUSER,SECRET_KEY" {
		t.Fatalf("filled = %v", filled)
	}
	if !strings.HasPrefix(env["SECRET_KEY"], "rc-demo-") || env["FIRST_SUPERUSER"] != "repocontainer-demo" {
		t.Fatalf("nilai demo salah: %v", env)
	}
	if env["PROJECT_NAME"] != "Full Stack" {
		t.Fatal("nilai yang sudah ada tidak boleh ditimpa")
	}
}

func TestPlaceholderSecrets(t *testing.T) {
	env := map[string]string{"SECRET_KEY": "changethis", "POSTGRES_PASSWORD": "change_me", "API_TOKEN": "<your-token>",
		"PROJECT_NAME": "changethis", "JWT_SECRET": "s3cr3t-asli-panjang"}
	filled := fillEnv(env, nil)
	if strings.Join(filled, ",") != "API_TOKEN,POSTGRES_PASSWORD,SECRET_KEY" {
		t.Fatalf("filled = %v", filled)
	}
	if env["PROJECT_NAME"] != "changethis" || env["JWT_SECRET"] != "s3cr3t-asli-panjang" {
		t.Fatalf("nilai non-placeholder / non-secret tidak boleh diubah: %v", env)
	}
	// Secret aplikasi kosong diisi; password infrastruktur kosong dibiarkan (berarti tanpa password).
	if !needsDemoSecret("APP_KEY", "") || needsDemoSecret("REDIS_PASSWORD", "") || needsDemoSecret("DB_PASSWORD", " ") {
		t.Fatal("aturan secret kosong salah")
	}
	if !needsDemoSecret("POSTGRES_PASSWORD", "changethis") {
		t.Fatal("placeholder password infrastruktur tetap harus diganti")
	}
}

func TestRedirectLocalhost(t *testing.T) {
	compose := "services:\n  backend:\n    build: .\n    depends_on:\n      db:\n        condition: service_healthy\n" +
		"  db:\n    image: postgres:18\n  cache:\n    image: redis:7-alpine\n  proxy:\n    image: traefik:v3.7\n"
	hosts := backingHosts(compose)
	if hosts["postgres"] != "db" || hosts["redis"] != "cache" || len(hosts) != 2 {
		t.Fatalf("backingHosts = %v", hosts)
	}
	cases := []struct{ key, in, want, svc string }{
		{"DATABASE_URL", "postgresql+psycopg://postgres:pw@localhost:5432/app", "postgresql+psycopg://postgres:pw@db:5432/app", "db"},
		{"REDIS_URL", "redis://127.0.0.1:6379/0", "redis://cache:6379/0", "cache"},
		{"POSTGRES_SERVER", "localhost", "db", "db"},
		{"DB_HOST", "127.0.0.1", "db", "db"},
		{"MONGO_URL", "mongodb://localhost:27017", "mongodb://localhost:27017", ""}, // tidak ada service mongo
		{"FRONTEND_HOST", "http://localhost:5173", "http://localhost:5173", ""},     // bukan layanan pendukung
		{"DATABASE_URL", "postgresql://u:p@db:5432/app", "postgresql://u:p@db:5432/app", ""},
	}
	for _, c := range cases {
		got, svc := redirectLocalhost(c.key, c.in, hosts)
		if got != c.want || svc != c.svc {
			t.Errorf("redirectLocalhost(%s=%s) = %q,%q want %q,%q", c.key, c.in, got, svc, c.want, c.svc)
		}
	}
}

func TestServiceHasEnvFile(t *testing.T) {
	c := "services:\n  api:\n    build: .\n    env_file: .env\n  web:\n    build: ./web\n    environment:\n      A: b\n"
	if !serviceHasEnvFile(c, "api") || serviceHasEnvFile(c, "web") {
		t.Fatal("deteksi env_file per service salah")
	}
}

func TestPatchEnvFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(f, []byte("# komentar\nSECRET_KEY=changethis\nexport DOMAIN=localhost\n"), 0o644)
	patchEnvFile(f, map[string]string{"SECRET_KEY": "baru", "EXTRA": "x"})
	got, _ := os.ReadFile(f)
	want := "# komentar\nSECRET_KEY=baru\nexport DOMAIN=localhost\n\nEXTRA=x\n"
	if string(got) != want {
		t.Fatalf("patch salah:\n%q\nwant\n%q", got, want)
	}
}

func TestCleanCmdEnvDropsSecrets(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "rahasia")
	t.Setenv("GITHUB_TOKEN", "rahasia")
	for _, kv := range cleanCmdEnv(map[string]string{"X": "1"}) {
		if strings.HasPrefix(kv, "DEEPSEEK_API_KEY=") || strings.HasPrefix(kv, "GITHUB_TOKEN=") {
			t.Fatalf("rahasia bocor ke env perintah: %s", kv)
		}
	}
}

const fastapiCompose = `services:
  backend:
    build:
      context: .
      dockerfile: backend/Dockerfile
    container_name: app-backend
    restart: always
    env_file:
      - path: backend/.env
        required: false
    environment:
      SECRET_KEY: ${SECRET_KEY:?Variable not set}
      DATABASE_URL: postgresql://postgres:${POSTGRES_PASSWORD:?Variable not set}@db:5432/app
      SMTP_HOST: ${SMTP_HOST}
      SENTRY_DSN: ${SENTRY_DSN:-}
    ports:
      - "8000:8000"
    depends_on:
      - db
  frontend:
    build:
      context: .
      dockerfile: frontend/Dockerfile
    ports:
      - "80:80"
  db:
    image: postgres:18
    env_file: .env
    volumes:
      - app-db-data:/var/lib/postgresql
  proxy:
    image: traefik:v3.7
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
volumes:
  app-db-data:
`

func TestParseServicesAndPlan(t *testing.T) {
	svcs := parseServices(fastapiCompose)
	var names []string
	for _, s := range svcs {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "backend,frontend,db,proxy" {
		t.Fatalf("services = %v", names)
	}
	if !svcs[0].Build || svcs[0].Context != "." || svcs[0].Dockerfile != "backend/Dockerfile" || svcs[2].Build {
		t.Fatalf("parse salah: %+v", svcs)
	}

	files := []generator.File{{Path: "docker-compose.yml", Content: fastapiCompose}}
	plan := planCompose(files, []string{"backend/Dockerfile", "frontend/Dockerfile"})
	if plan == nil || !plan.uses("backend/Dockerfile") || plan.uses("Dockerfile") {
		t.Fatalf("plan salah: %+v", plan)
	}
	// Compose merujuk Dockerfile yang tidak divalidasi → tidak pakai mode compose.
	if planCompose(files, []string{"backend/Dockerfile"}) != nil {
		t.Fatal("harus nil jika Dockerfile compose tidak ikut divalidasi")
	}
	// Satu service pun dijalankan lewat compose agar environment/command-nya ikut diuji.
	single := []generator.File{{Path: "docker-compose.yml", Content: "services:\n  app:\n    build: .\n    environment:\n      SESSION_DRIVER: file\n    ports:\n      - \"3000:3000\"\n"}}
	if p := planCompose(single, []string{"Dockerfile"}); p == nil || !p.uses("Dockerfile") {
		t.Fatal("satu service dengan compose harus memakai mode compose")
	}
	// Tanpa compose → nil (mode docker run).
	if planCompose([]generator.File{{Path: "Dockerfile", Content: "FROM x"}}, []string{"Dockerfile"}) != nil {
		t.Fatal("tanpa compose harus nil")
	}
}

func TestRequiredEnvAndEnvFiles(t *testing.T) {
	if got := strings.Join(requiredEnv(fastapiCompose), ","); got != "POSTGRES_PASSWORD,SECRET_KEY" {
		t.Fatalf("requiredEnv = %s", got)
	}
	if got := strings.Join(envFilesOf(fastapiCompose), ","); got != "backend/.env,.env" {
		t.Fatalf("envFilesOf = %s", got)
	}
}

func TestComposeOverride(t *testing.T) {
	plan := &composePlan{file: "docker-compose.yml", content: fastapiCompose, services: parseServices(fastapiCompose)}
	kept := map[string]BuildResult{
		"backend/Dockerfile":  {image: "repocontainer-validate:aaa"},
		"frontend/Dockerfile": {image: "repocontainer-validate:bbb"},
	}
	out := composeOverride(plan, kept, map[string]string{"backend": "8000", "frontend": "80"}, map[string]string{"frontend": ".rc-run.svc2.env"}, nil)
	for _, want := range []string{
		"pull_policy: never\n    env_file:\n      - \".rc-run.svc2.env\"\n",
		"  backend:\n    container_name: !reset null\n    restart: !reset null\n    image: repocontainer-validate:aaa\n    build: !reset null",
		"ports: !override\n      - \"127.0.0.1::8000\"",
		"ports: !override\n      - \"127.0.0.1::80\"",
		"  db:\n    container_name: !reset null\n    restart: !reset null\n    ports: !reset []\n",
		"  proxy:\n    container_name: !reset null\n    restart: !reset null\n    ports: !reset []\n    volumes: !reset []\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("override tidak mengandung:\n%s\n--- hasil:\n%s", want, out)
		}
	}
	if serviceMountsDockerSock(fastapiCompose, "db") || !serviceMountsDockerSock(fastapiCompose, "proxy") {
		t.Error("deteksi docker.sock salah")
	}
}
