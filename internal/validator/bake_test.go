package validator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bakeCompose = `services:
  app:
    build: .
    depends_on:
      mongo:
        condition: service_healthy
  mongo:
    image: mongo:7
    volumes:
      - mongodata:/data/db
      - ./mongo-init.js:/docker-entrypoint-initdb.d/mongo-init.js:ro
      - type: bind
        source: ./initdb
        target: /docker-entrypoint-initdb.d/more
      - /etc/localtime:/etc/localtime:ro
  cache:
    image: redis:7
volumes:
  mongodata:
`

func TestServiceVolumes(t *testing.T) {
	got := serviceVolumes(serviceBlock(bakeCompose, "mongo"))
	var s []string
	for _, v := range got {
		s = append(s, v.short())
	}
	want := "mongodata:/data/db|./mongo-init.js:/docker-entrypoint-initdb.d/mongo-init.js:ro|./initdb:/docker-entrypoint-initdb.d/more|/etc/localtime:/etc/localtime:ro"
	if strings.Join(s, "|") != want {
		t.Fatalf("volumes = %s", strings.Join(s, "|"))
	}
	if got[0].bind() || !got[1].relative() || !got[2].relative() || !got[3].bind() || got[3].relative() {
		t.Fatalf("klasifikasi salah: %+v", got)
	}
	if len(serviceVolumes(serviceBlock(bakeCompose, "cache"))) != 0 {
		t.Fatal("cache tidak punya volume")
	}
}

func TestBakeMountsSkipsWithoutRelativeBinds(t *testing.T) {
	// Service tanpa bind mount relatif tidak perlu image turunan (tanpa memanggil docker).
	src := t.TempDir()
	plan := &composePlan{file: "docker-compose.yml", content: "services:\n  app:\n    build: .\n  db:\n    image: postgres:16\n    volumes:\n      - pg:/var/lib/postgresql/data\n",
		services: parseServices("services:\n  app:\n    build: .\n  db:\n    image: postgres:16\n")}
	v := &Validator{}
	baked, imgs := v.bakeMounts(context.Background(), src, "rc-run-x", plan, func(Event) {})
	if len(baked) != 0 || len(imgs) != 0 {
		t.Fatalf("tidak boleh ada bake: %v %v", baked, imgs)
	}
	if _, err := os.Stat(filepath.Join(src, ".rc-run.bake")); err == nil {
		t.Fatal("folder bake tidak boleh tersisa")
	}
}

func TestComposeOverrideBaked(t *testing.T) {
	plan := &composePlan{file: "docker-compose.yml", content: bakeCompose, services: parseServices(bakeCompose)}
	kept := map[string]BuildResult{"Dockerfile": {image: "repocontainer-validate:abc"}}
	out := composeOverride(plan, kept, map[string]string{"app": "10001"}, nil, map[string]bakedSvc{
		"mongo": {image: "rc-run-x-mongo-files", keep: []string{"mongodata:/data/db", "/etc/localtime:/etc/localtime:ro"}},
	})
	mongo := serviceBlock(out, "mongo")
	for _, want := range []string{"image: rc-run-x-mongo-files", "pull_policy: never", "volumes: !override", `- "mongodata:/data/db"`} {
		if !strings.Contains(mongo, want) {
			t.Fatalf("override mongo tidak memuat %q:\n%s", want, mongo)
		}
	}
	if strings.Contains(mongo, "mongo-init.js") {
		t.Fatalf("bind mount relatif harus diganti image:\n%s", mongo)
	}
	if strings.Contains(serviceBlock(out, "cache"), "image:") {
		t.Fatal("service tanpa bake tidak boleh diganti image-nya")
	}
}

func TestCopyPath(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "initdb", "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "initdb", "a.sql"), []byte("select 1;"), 0o600)
	os.WriteFile(filepath.Join(src, "initdb", "sub", "b.sh"), []byte("echo"), 0o755)
	dst := filepath.Join(t.TempDir(), "m0")
	if err := copyPath(filepath.Join(src, "initdb"), dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "sub", "b.sh")); string(b) != "echo" {
		t.Fatal("isi subfolder tidak tersalin")
	}
	if fi, _ := os.Stat(filepath.Join(dst, "a.sql")); fi.Mode().Perm()&0o044 == 0 {
		t.Fatal("file salinan harus bisa dibaca user lain di dalam image")
	}
}
