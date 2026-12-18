package validator

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"repocontainer/internal/generator"
)

func makeTarGz(t *testing.T, entries []tar.Header, bodies map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range entries {
		h := h
		body := bodies[h.Name]
		h.Size = int64(len(body))
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			tw.Write([]byte(body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractSafe(t *testing.T) {
	data := makeTarGz(t, []tar.Header{
		{Name: "owner-repo-abc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "owner-repo-abc/package.json", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "owner-repo-abc/mvnw", Typeflag: tar.TypeReg, Mode: 0o755},
		{Name: "owner-repo-abc/../../evil.txt", Typeflag: tar.TypeReg, Mode: 0o644},
		{Name: "owner-repo-abc/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
	}, map[string]string{
		"owner-repo-abc/package.json":   `{"name":"x"}`,
		"owner-repo-abc/mvnw":           "#!/bin/sh",
		"owner-repo-abc/../../evil.txt": "pwned",
	})
	dir := t.TempDir()
	n, err := extractTarGz(bytes.NewReader(data), dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("diharapkan 2 file terekstrak, dapat %d", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
		t.Fatal("package.json tidak terekstrak")
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err == nil {
		t.Fatal("symlink seharusnya dilewati")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(dir)), "evil.txt")); err == nil {
		t.Fatal("path traversal tidak dicegah")
	}
}

func TestExtractTooLarge(t *testing.T) {
	data := makeTarGz(t, []tar.Header{{Name: "r/big", Typeflag: tar.TypeReg, Mode: 0o644}},
		map[string]string{"r/big": string(make([]byte, 2048))})
	if _, err := extractTarGz(bytes.NewReader(data), t.TempDir(), 1024); err != errTooLarge {
		t.Fatalf("diharapkan errTooLarge, dapat %v", err)
	}
}

func TestDockerfilesOfAndWrite(t *testing.T) {
	files := []generator.File{
		{Path: "frontend/Dockerfile", Content: "FROM a:1\n"},
		{Path: "docker-compose.yml", Content: "services: {}\n"},
		{Path: "backend/Dockerfile", Content: "FROM b:1\n"},
		{Path: "../escape", Content: "x"},
	}
	got := dockerfilesOf(files)
	if len(got) != 2 || got[0] != "backend/Dockerfile" || got[1] != "frontend/Dockerfile" {
		t.Fatalf("dockerfilesOf salah: %v", got)
	}
	dir := t.TempDir()
	if err := writeFiles(dir, files); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "backend", "Dockerfile")); string(b) != "FROM b:1\n" {
		t.Fatal("Dockerfile backend tidak tertulis")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape")); err == nil {
		t.Fatal("writeFiles tidak boleh menulis di luar root")
	}
}

func TestFirstErrorLine(t *testing.T) {
	log := "#5 [2/4] COPY nx.json ./\n#5 ERROR: failed to calculate checksum: \"/nx.json\": not found\nother\nERROR: failed to build: failed to solve: lstat nx.json: not found"
	if got := firstErrorLine(log, nil); got != "ERROR: failed to build: failed to solve: lstat nx.json: not found" {
		t.Fatalf("dapat %q", got)
	}
}
