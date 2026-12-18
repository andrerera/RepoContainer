package validator

import (
	"strings"
	"testing"
	"time"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/generator"
)

const docsCompose = `services:
  app:
    build: .
    command: sh -c "npx prisma migrate deploy && npm start"
    ports:
      - "8080:3000"
    environment:
      DATABASE_URL: postgresql://app:${POSTGRES_PASSWORD}@db:5432/app
      JWT_SECRET: ${JWT_SECRET:?wajib}
      REDIS_URL: redis://user:pw123@cache:6379
      LOG_LEVEL: info
    depends_on:
      db:
        condition: service_healthy
  db:
    image: postgres:19.0
    ports:
      - "127.0.0.1:5432:5432"
    volumes:
      - pgdata:/var/lib/postgresql
volumes:
  pgdata:
`

func docsFixture() docsInput {
	return docsInput{
		Analysis: &analyzer.Analysis{
			Repo:     analyzer.RepoInfo{Name: "demo-api", FullName: "acme/demo-api", Branch: "main", URL: "https://github.com/acme/demo-api"},
			Stack:    analyzer.Stack{Runtime: "node", Version: "22", Frameworks: []string{"Express", "Prisma"}, PackageManager: "npm", Port: 3000},
			Warnings: []string{"Repositori sudah memiliki file Docker: Dockerfile."},
		},
		Files: []generator.File{
			{Path: "Dockerfile", Content: "FROM node:22-alpine\nUSER node\nCMD [\"npm\",\"start\"]\n"},
			{Path: ".dockerignore", Content: "node_modules\n"},
			{Path: "docker-compose.yml", Content: docsCompose},
			{Path: ".env.example", Content: "JWT_SECRET=\nNODE_ENV=production\n"},
		},
		Builds:      []BuildResult{{Dockerfile: "Dockerfile", Context: ".", OK: true, Seconds: 36, ImageSize: "692 MB"}},
		Attempts:    2,
		MaxAttempts: 3,
		Run: &RunResult{OK: true, Mode: "compose", HTTPStatus: 200, Seconds: 9.7, Port: "3000",
			Services: []ServiceResult{{Name: "app", OK: true, HTTPStatus: 200, Port: "3000"}},
			Notes: []string{"Env diambil dari file .env/.env.example di repositori (4 variabel).",
				"Layanan pendukung ikut berjalan: db. Database dimulai kosong."}},
		History: []attemptNote{{Attempt: 1, Problem: "build lolos, tetapi aplikasi gagal berjalan: exit code 1",
			Fix: "Menambahkan DATABASE_URL | yang mengarah ke service db."}},
		Env: map[string]string{
			"JWT_SECRET":        "rahasia-asli-jangan-bocor",
			"POSTGRES_PASSWORD": "rc-demo-abc123",
			"DATABASE_URL":      "postgresql://postgres:supersecret@localhost:5432/app",
			"NODE_ENV":          "production",
			"PROJECT_NAME":      demoValue,
		},
		Now: time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC),
	}
}

func TestBuildDocs(t *testing.T) {
	doc := buildDocs(docsFixture())
	if doc.Path != DocsFile || !IsGeneratedDocs(doc) {
		t.Fatalf("file dokumentasi salah: %s", doc.Path)
	}
	c := doc.Content
	for _, want := range []string{
		"# demo-api — Panduan Docker",
		"pada 13 Desember 2026 15:00 UTC untuk repositori",
		"halaman `/` membalas HTTP 200 dalam 9.7 detik lewat `docker compose up`",
		"| Stack | Node 22 · Express, Prisma · npm · port 3000 |",
		"| Layanan pendukung | db |",
		"http://localhost:8080/",
		"cp .env.example .env",
		"docker compose up --build -d",
		"| `app` | build `Dockerfile` | 8080 → 3000 | ✓ HTTP 200 |",
		"| `db` | image `postgres:19.0` | 5432 → 5432 | ✓ berjalan |",
		"| `JWT_SECRET` | ya | diatur di `docker-compose.yml` dari nilai di `.env` (rahasia) |",
		"| `NODE_ENV` | – | contoh: `production` |",
		"| `POSTGRES_PASSWORD` | – | rahasia — isi nilai acak yang kuat |",
		"| `DATABASE_URL` | – | diatur di `docker-compose.yml` dari nilai di `.env` |",
		"| `REDIS_URL` | – | diatur di `docker-compose.yml`: `redis://user:***@cache:6379` |",
		"| `LOG_LEVEL` | – | diatur di `docker-compose.yml`: `info` |",
		"Migrasi dijalankan otomatis saat container start: `npx prisma migrate deploy`",
		"`docker compose down -v`",
		"| `Dockerfile` | `.` | 36 dtk | 692 MB |",
		"Build lolos pada percobaan ke-2 dari maksimal 3.",
		"**Percobaan 1** — build lolos, tetapi aplikasi gagal berjalan: exit code 1",
		"Perbaikan: Menambahkan DATABASE_URL \\| yang mengarah ke service db.",
		"- Repositori sudah memiliki file Docker: Dockerfile.",
		"| `docker-compose.yml` | menjalankan seluruh stack",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("dokumentasi tidak memuat:\n  %s\n--- isi:\n%s", want, c)
		}
	}
	// Nilai secret dan nilai demo uji jalan tidak boleh muncul.
	for _, leak := range []string{"rahasia-asli-jangan-bocor", "supersecret", "pw123", "rc-demo-abc123", demoValue,
		"Env diambil", "Layanan pendukung ikut berjalan"} {
		if strings.Contains(c, leak) {
			t.Errorf("dokumentasi membocorkan %q", leak)
		}
	}
}

func TestBuildDocsWithoutCompose(t *testing.T) {
	in := docsFixture()
	in.Files = []generator.File{{Path: "Dockerfile", Content: "FROM nginx:1.27-alpine\n"}}
	in.Run = &RunResult{OK: true, Mode: "container", HTTPStatus: 200, Seconds: 0.4, Port: "80"}
	in.Env = nil
	in.History = nil
	c := buildDocs(in).Content
	for _, want := range []string{"docker build -t demo-api -f Dockerfile .", "docker run --rm -p 80:80 demo-api",
		"http://localhost:80/", "lewat `docker run`"} {
		if !strings.Contains(c, want) {
			t.Errorf("tidak memuat %q\n%s", want, c)
		}
	}
	if strings.Contains(c, "## Service") || strings.Contains(c, "## Variabel lingkungan") || strings.Contains(c, "Riwayat perbaikan") {
		t.Errorf("bagian yang tidak relevan ikut muncul:\n%s", c)
	}
}

func TestBuildDocsInitScript(t *testing.T) {
	in := docsFixture()
	compose := strings.Replace(bakeCompose, "    build: .\n", "    build: .\n    environment:\n      DBUSER: mongection\n      DBPASS: mongection\n", 1)
	in.Files = []generator.File{
		{Path: "Dockerfile", Content: "FROM node:22-alpine\nEXPOSE 10001\n"},
		{Path: "docker-compose.yml", Content: compose},
		{Path: "mongo-init.js", Content: "db.createUser({})"},
	}
	in.Env = nil
	in.History = nil
	c := buildDocs(in).Content
	for _, want := range []string{
		"| `mongo-init.js` | skrip inisialisasi database `mongo`",
		"Skrip inisialisasi `initdb`, `mongo-init.js` dijalankan otomatis",
		"| `DBUSER` | – | diatur di `docker-compose.yml`: `mongection` |",
		"| `DBPASS` | – | rahasia, diatur di `docker-compose.yml`",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("tidak memuat %q\n%s", want, c)
		}
	}
	if strings.Contains(c, "migrasi tidak dijalankan otomatis") {
		t.Errorf("catatan migrasi kosong tidak relevan bila ada skrip init:\n%s", c)
	}
}

func TestServiceBlockIgnoresDependsOn(t *testing.T) {
	if b := serviceBlock(docsCompose, "db"); !strings.Contains(b, "image: postgres:19.0") {
		t.Fatalf("blok db salah:\n%s", b)
	}
	if strings.Contains(serviceBlock(docsCompose, "app"), "postgres:19.0") {
		t.Fatal("blok app tidak boleh ikut memuat service db")
	}
	if serviceBlock(docsCompose, "pgdata") != "" {
		t.Fatal("volume top-level bukan service")
	}
}

func TestComposeEnvironment(t *testing.T) {
	block := "    build: .\n    environment:\n      - NODE_ENV=production\n      - \"PORT=3000\"\n    ports:\n      - \"3000:3000\"\n"
	env := composeEnvironment(block)
	if len(env) != 2 || env["NODE_ENV"] != "production" || env["PORT"] != "3000" {
		t.Fatalf("composeEnvironment (list) = %v", env)
	}
	if env := composeEnvironment(serviceBlock(docsCompose, "app")); env["LOG_LEVEL"] != "info" || len(env) != 4 {
		t.Fatalf("composeEnvironment (map) = %v", env)
	}
}

func TestComposePorts(t *testing.T) {
	block := "    ports:\n      - \"8080:80\"\n      - 3000\n      - \"127.0.0.1:9000:9000/tcp\"\n    environment:\n      - \"A=1:2\"\n"
	if got := composePorts(block); got != "8080 → 80, acak → 3000, 9000 → 9000" {
		t.Fatalf("composePorts = %q", got)
	}
}
