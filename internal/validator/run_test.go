package validator

import (
	"strings"
	"testing"

	"repocontainer/internal/analyzer"
)

func TestPickPort(t *testing.T) {
	cases := []struct {
		json   string
		prefer int
		want   string
	}{
		{`{"3000/tcp":{}}`, 0, "3000"},
		{`{"8080/tcp":{},"80/tcp":{}}`, 0, "80"},
		{`{"8080/tcp":{},"80/tcp":{}}`, 8080, "8080"},
		{`{"53/udp":{},"9000/tcp":{}}`, 0, "9000"},
		{`null`, 3000, ""},
		{``, 0, ""},
	}
	for _, c := range cases {
		if got := pickPort(c.json, c.prefer); got != c.want {
			t.Errorf("pickPort(%q, %d) = %q, want %q", c.json, c.prefer, got, c.want)
		}
	}
}

func TestParseHostPort(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:55001\n":           "55001",
		"127.0.0.1:32768\n[::1]:32768": "32768",
		"":                            "",
	}
	for in, want := range cases {
		if got := parseHostPort(in); got != want {
			t.Errorf("parseHostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPortHint(t *testing.T) {
	cases := []struct{ logs, expected, want string }{
		{"[GIN-debug] GET /ace-example --> main.setupRouter.func1 (3 handlers)\n[GIN-debug] Listening and serving HTTP on :3333", "8080", "port 3333"},
		{"INFO:     Uvicorn running on http://127.0.0.1:8000 (Press CTRL+C to quit)", "8000", "127.0.0.1:8000"},
		{"INFO:     Uvicorn running on http://0.0.0.0:8000", "8000", ""},
		{"2026/12/13 13:35:41 server up on port 3000", "8080", "port 3000"},
		{"Tomcat started on port 8080 (http) with context path '/'", "8080", ""},
		{"2026/12/13 13:35:41 connecting to db", "8080", ""},
		{"Server berjalan pada http://localhost:5000", "5000", "localhost:5000"},
		{"Server berjalan pada http://localhost:5000", "3000", "port 5000"},
	}
	for _, c := range cases {
		got := portHint(c.logs, c.expected)
		if (c.want == "") != (got == "") || (c.want != "" && !strings.Contains(got, c.want)) {
			t.Errorf("portHint(%q, %s) = %q, want mengandung %q", c.logs, c.expected, got, c.want)
		}
	}
}

func TestLocalOnlyListen(t *testing.T) {
	cases := map[string]string{
		"[nodemon] starting `node ./src/server.js`\nServer berjalan pada http://localhost:5000": "localhost:5000",
		"INFO:     Uvicorn running on http://127.0.0.1:8000 (Press CTRL+C to quit)":            "127.0.0.1:8000",
		"INFO:     Uvicorn running on http://0.0.0.0:8000":                                     "",
		// Dev server: alamat lokal + alamat jaringan → listen di semua interface.
		"  ➜  Local:   http://localhost:5173/\n  ➜  Network: http://172.18.0.2:5173/": "",
		// Fiber menulis 127.0.0.1 di banner tetapi bind di 0.0.0.0.
		"│ http://127.0.0.1:4000 │\n│ (bound on host 0.0.0.0 and port 4000) │": "",
		"connecting to db at localhost:5432":                                      "",
		"[GIN-debug] Listening and serving HTTP on :3333":                         "",
	}
	for logs, want := range cases {
		if got := localOnlyListen(logs); got != want {
			t.Errorf("localOnlyListen(%q) = %q, mau %q", logs, got, want)
		}
	}
}

func TestBodyText(t *testing.T) {
	in := `<html><head><style>b{color:red}</style><script>var x=1</script></head><body>
<br /><b>Fatal error</b>:  Uncaught RuntimeException: require PHP &quot;&gt;= 8.4.1&quot;.
</body></html>`
	got := bodyText([]byte(in))
	if got != `Fatal error : Uncaught RuntimeException: require PHP ">= 8.4.1".` {
		t.Fatalf("bodyText = %q", got)
	}
	if long := bodyText([]byte(strings.Repeat("a", 5000))); len(long) > 3010 {
		t.Fatalf("body tidak dipotong: %d", len(long))
	}
}

func TestPrimaryDockerfile(t *testing.T) {
	if got := primaryDockerfile([]string{"api/Dockerfile", "Dockerfile"}); got != "Dockerfile" {
		t.Errorf("root harus diutamakan, dapat %q", got)
	}
	if got := primaryDockerfile([]string{"backend/Dockerfile", "frontend/Dockerfile"}); got != "backend/Dockerfile" {
		t.Errorf("dapat %q", got)
	}
	if got := primaryDockerfile(nil); got != "" {
		t.Errorf("dapat %q", got)
	}
}

func TestStackFor(t *testing.T) {
	a := &analyzer.Analysis{
		Stack:      analyzer.Stack{Name: "root", Port: 3000},
		Components: []analyzer.Stack{{Name: "api", AppDir: "backend", Port: 8000}, {Name: "web", AppDir: "frontend", Port: 80}},
	}
	if s := stackFor(a, "backend/Dockerfile"); s.Port != 8000 {
		t.Errorf("backend: port %d", s.Port)
	}
	if s := stackFor(a, "Dockerfile"); s.Name != "root" {
		t.Errorf("root: %q", s.Name)
	}
	if s := stackFor(nil, "Dockerfile"); s.Port != 0 {
		t.Errorf("nil analysis harus kosong")
	}
}
