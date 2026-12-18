package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestFindLocalRefsMongection(t *testing.T) {
	src := writeTree(t, map[string]string{
		// Backend Express: header CORS & log, bukan panggilan dari browser.
		"src/app.js": "const express = require('express');\nresponse.header(\"Access-Control-Allow-Origin\", \"http://localhost:10001\");\nserver.listen(10001);\n",
		"src/public/view/register.html": "<script>\n  // request.open(\"POST\", \"http://localhost:9999/old\");\n" +
			"  request.open(\"POST\", \"http://localhost:10001/register\");\n</script>",
		"src/public/view/login.html":          "<script>request.open(\"POST\", \"http://127.0.0.1:10001/login\");</script>",
		"frontend/.env.example":                "VITE_API_URL=http://localhost:8000\nDATABASE_URL=postgres://u:p@localhost:5432/db\nSERVER_URL=http://localhost:7000\n",
		"frontend/src/api.ts":                  "export const api = axios.create({ baseURL: 'http://localhost:8000/api' });",
		"frontend/vite.config.ts":              "proxy: { '/api': 'http://localhost:8000' }",
		"frontend/src/App.test.tsx":            "fetch('http://localhost:8000/x')",
		"node_modules/lib/index.html":          "<a href=\"http://localhost:1234\">",
		"README.md":                            "Open http://localhost:10001",
		"docs/guide.html":                      "http://localhost:4000",
		"frontend/src/Header.jsx":              "console.log('dev server http://localhost:5173')",
	})
	got := map[string]bool{}
	for _, r := range findLocalRefs(src) {
		got[r.File+":"+r.Port] = true
	}
	want := []string{"src/public/view/register.html:10001", "src/public/view/login.html:10001",
		"frontend/.env.example:8000", "frontend/src/api.ts:8000"}
	for _, w := range want {
		if !got[w] {
			t.Errorf("tidak terdeteksi: %s (dapat %v)", w, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("deteksi berlebih: %v", got)
	}
}

func TestPlanPortPins(t *testing.T) {
	refs := []localRef{
		{URL: "http://localhost:10001", Port: "10001", File: "a.html", Line: 3},
		{URL: "http://localhost:8000", Port: "8000", File: "api.ts", Line: 1},
		{URL: "http://localhost:3000", Port: "3000", File: "b.html", Line: 9},
	}
	targets := []pinTarget{
		{Name: "web", ContainerPort: "80", HostPorts: []string{"3000"}}, // compose "3000:80"
		{Name: "api", ContainerPort: "8000"},
		{Name: "app", ContainerPort: "10001", HostPorts: []string{"8080"}},
	}
	pins := planPortPins(refs, targets)
	got := map[string]string{}
	for _, p := range pins {
		if p.Matched {
			got[p.Port] = p.Service + ">" + p.Target
		} else {
			got[p.Port] = "-"
		}
	}
	want := map[string]string{"10001": "app>10001", "8000": "api>8000", "3000": "web>80"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("port %s: dapat %q, mau %q", k, got[k], v)
		}
	}
	// Port tanpa service.
	if p := planPortPins([]localRef{{Port: "5000"}}, targets); p[0].Matched {
		t.Errorf("port 5000 tidak boleh cocok: %+v", p[0])
	}
}

func TestChoosePinsNotes(t *testing.T) {
	refs := []localRef{{URL: "http://localhost:10001", Port: "10001", File: "src/public/view/register.html", Line: 31}}
	unmatched := planPortPins([]localRef{{URL: "http://localhost:5000", Port: "5000", File: "x.html", Line: 1}},
		[]pinTarget{{ContainerPort: "10001"}})

	remote := &Validator{cfg: Config{RunPublicHost: "demo.example.com"}}
	fixed, notes := remote.choosePins(planPortPins(refs, []pinTarget{{ContainerPort: "10001"}}), func(string) string { return "x" })
	if len(fixed) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "demo.example.com") {
		t.Fatalf("host publik bukan localhost tidak boleh memasang port tetap: %v %v", fixed, notes)
	}
	_, notes = remote.choosePins(unmatched, func(string) string { return "x" })
	if len(notes) != 1 || !strings.Contains(notes[0], "tidak ada service") {
		t.Fatalf("catatan port tanpa service: %v", notes)
	}

	n := pinNote(portPin{Port: "10001", Target: "10001", Refs: refs}, "container demo")
	for _, w := range []string{"http://localhost:10001", "register.html:31", `"10001:10001"`, "path relatif"} {
		if !strings.Contains(n, w) {
			t.Errorf("catatan tidak memuat %q: %s", w, n)
		}
	}
	if got := replacePinNote([]string{"env", n}, "10001"); got[0] != "env" || !strings.Contains(got[1], "dipindah ke port acak") {
		t.Errorf("replacePinNote: %v", got)
	}
}

func TestComposeOverrideFixedPort(t *testing.T) {
	compose := "services:\n  app:\n    build: .\n    ports:\n      - \"8080:10001\"\n  mongo:\n    image: mongo:7\n"
	plan := &composePlan{file: "docker-compose.yml", content: compose, services: parseServices(compose)}
	kept := map[string]BuildResult{"Dockerfile": {image: "img:1"}}
	out := composeOverrideFixed(plan, kept, map[string]string{"app": "10001"}, map[string]string{"app": "10001"}, nil, nil)
	if !strings.Contains(out, `- "127.0.0.1:10001:10001"`) {
		t.Fatalf("port tetap tidak dipasang:\n%s", out)
	}
	if out := composeOverride(plan, kept, map[string]string{"app": "10001"}, nil, nil); !strings.Contains(out, `- "127.0.0.1::10001"`) {
		t.Fatalf("tanpa port tetap harus port acak:\n%s", out)
	}
	if hp := composeHostPorts(serviceBlock(compose, "app")); len(hp) != 1 || hp[0] != "8080" {
		t.Fatalf("composeHostPorts = %v", hp)
	}
}

func TestPortBindError(t *testing.T) {
	for _, s := range []string{
		"Bind for 127.0.0.1:10001 failed: port is already allocated",
		"Error response from daemon: ports are not available: exposing port TCP 127.0.0.1:10001 -> 0.0.0.0:0: listen tcp 127.0.0.1:10001: bind: Only one usage of each socket address",
		"listen tcp 127.0.0.1:10001: bind: address already in use",
	} {
		if !portBindError(s) {
			t.Errorf("tidak dikenali: %s", s)
		}
	}
	if portBindError("exec /app/app: no such file or directory") {
		t.Error("error lain dianggap port")
	}
}
