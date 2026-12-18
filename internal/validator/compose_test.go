package validator

import (
	"testing"

	"repocontainer/internal/generator"
)

func TestBuildContexts(t *testing.T) {
	compose := `services:
  backend:
    build:
      context: .            # root: butuh uv.lock & frontend/
      dockerfile: backend/Dockerfile
    ports:
      - "8000:8000"

  frontend:
    build: ./frontend
  worker:
    build:
      context: "./worker"
    environment:
      - X=1
  evil:
    build:
      context: ../luar
  db:
    image: postgres:18
`
	got := buildContexts([]generator.File{{Path: "docker-compose.yml", Content: compose}})
	want := map[string]string{
		"backend/Dockerfile":  ".",
		"frontend/Dockerfile": "frontend",
		"worker/Dockerfile":   "worker",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: context %q, want %q", k, got[k], v)
		}
	}

	if c := contextFor("backend/Dockerfile", got); c != "." {
		t.Errorf("contextFor backend = %q", c)
	}
	if c := contextFor("api/Dockerfile", got); c != "api" {
		t.Errorf("tanpa compose harus folder Dockerfile, dapat %q", c)
	}
	if c := contextFor("Dockerfile", nil); c != "." {
		t.Errorf("root Dockerfile = %q", c)
	}
}

func TestBuildContextsIgnoresNonCompose(t *testing.T) {
	got := buildContexts([]generator.File{{Path: "backend/docker-compose.yml", Content: "services:\n  a:\n    build: .\n"}})
	if len(got) != 0 {
		t.Fatalf("compose di subfolder tidak dipakai: %v", got)
	}
}
