package analyzer

import (
	"strings"
	"testing"
)

// Pola go-messagingApp: env dibaca lewat pembungkus env.GetEnv(key, default) di banyak file,
// dan dua server Fiber listen di APP_HOST (default localhost) dengan port dari env.
const (
	msgMain = `package main

func main() {
	app := bootstrap.NewApplication()
	log.Fatal(app.Listen(fmt.Sprintf("%s:%s", env.GetEnv("APP_HOST", "localhost"), env.GetEnv("APP_PORT", "4000"))))
}
`
	msgSetup = `func SetupDatabase() {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s", env.GetEnv("DB_USER", ""), env.GetEnv("DB_PASSWORD", ""), env.GetEnv("DB_HOST", "127.0.0.1"), env.GetEnv("DB_PORT", "3306"), env.GetEnv("DB_NAME", ""))
}
func SetupMongoDB() {
	uri := env.GetEnv("MONGODB_URI", "")
}
`
	msgWS = `func ServerWSMessaging(app *fiber.App) {
	log.Fatal(app.Listen(fmt.Sprintf("%s:%s", env.GetEnv("APP_HOST", "localhost"), env.GetEnv("APP_PORT_SOCKET", "8080"))))
}
`
	msgEnv = `func GetEnv(key, def string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return def
}
`
)

func TestEnvWrapperAndListens(t *testing.T) {
	cf := &CodeFacts{}
	seen := map[string]bool{}
	extractFacts(cf, "go", "main.go", msgMain, seen)
	extractFacts(cf, "go", "pkg/env/env.go", msgEnv, seen)
	extractEnvFacts(cf, "go", "app/ws/messaging.go", msgWS, seen)
	extractEnvFacts(cf, "go", "pkg/database/setup.go", msgSetup, seen)

	want := "APP_HOST,APP_PORT,APP_PORT_SOCKET,DB_USER,DB_PASSWORD,DB_HOST,DB_PORT,DB_NAME,MONGODB_URI"
	if got := strings.Join(cf.EnvVars, ","); got != want {
		t.Errorf("env = %s\nmau  %s", got, want)
	}
	if cf.EnvDefaults["APP_HOST"] != "localhost" || cf.EnvDefaults["APP_PORT"] != "4000" || cf.EnvDefaults["DB_HOST"] != "127.0.0.1" {
		t.Errorf("defaults = %v", cf.EnvDefaults)
	}
	if _, ok := cf.EnvDefaults["MONGODB_URI"]; ok {
		t.Errorf("default kosong tidak boleh dicatat: %v", cf.EnvDefaults)
	}
	if len(cf.Listens) != 2 {
		t.Fatalf("listens = %+v", cf.Listens)
	}
	if l := cf.Listens[0]; l.File != "main.go" || l.HostEnv != "APP_HOST" || l.HostDefault != "localhost" || l.PortEnv != "APP_PORT" || l.Port != 4000 {
		t.Errorf("listen utama = %+v", l)
	}
	if l := cf.Listens[1]; l.PortEnv != "APP_PORT_SOCKET" || l.Port != 8080 {
		t.Errorf("listen websocket = %+v", l)
	}

	st := newStack()
	st.Runtime, st.Entrypoint, st.Port = "go", ".", 8080
	st.Info["portGuess"] = "true"
	a := &Analysis{}
	applyListens(&st, cf, a)
	if st.Port != 4000 || st.Info["portFrom"] != "main.go" {
		t.Errorf("port = %d (%s), mau 4000 dari main.go", st.Port, st.Info["portFrom"])
	}
	if len(a.Warnings) != 1 || !strings.Contains(a.Warnings[0], "APP_HOST=0.0.0.0") {
		t.Errorf("warnings = %v", a.Warnings)
	}
}

// Port dari literal di kode (applyCodePorts) tidak ditimpa default env.
func TestApplyListensKeepsLiteralPort(t *testing.T) {
	st := newStack()
	st.Runtime, st.Entrypoint, st.Port = "go", ".", 3333
	st.Info["portFrom"] = "main.go"
	cf := &CodeFacts{Listens: []Listen{{File: "main.go", PortEnv: "PORT", Port: 9000, HostEnv: "HOST", HostDefault: "0.0.0.0"}}}
	a := &Analysis{}
	applyListens(&st, cf, a)
	if st.Port != 3333 || len(a.Warnings) != 0 {
		t.Errorf("port = %d, warnings = %v", st.Port, a.Warnings)
	}
}

func TestEnvWrapperVariants(t *testing.T) {
	cases := []struct {
		runtime, line, env, def string
	}{
		{"node", `const port = getEnv('PORT', '3000')`, "PORT", "3000"},
		{"node", `const url = config.mustGetEnv("REDIS_URL")`, "REDIS_URL", ""},
		{"node", `const host = process.env.HOST || '0.0.0.0'`, "HOST", "0.0.0.0"},
		{"python", `SECRET = os.environ.get("SECRET_KEY", "dev")`, "SECRET_KEY", "dev"},
		{"python", `DEBUG = get_env("DEBUG", default="false")`, "DEBUG", "false"},
		{"go", `addr := envOr("LISTEN_ADDR", ":8080")`, "LISTEN_ADDR", ":8080"},
	}
	for _, c := range cases {
		cf := &CodeFacts{}
		extractFacts(cf, c.runtime, "f", c.line+"\n", map[string]bool{})
		if len(cf.EnvVars) != 1 || cf.EnvVars[0] != c.env || cf.EnvDefaults[c.env] != c.def {
			t.Errorf("%s: env=%v defaults=%v", c.line, cf.EnvVars, cf.EnvDefaults)
		}
	}
	// Bukan pembacaan env: kunci huruf kecil / bukan literal / fungsi lain.
	for _, line := range []string{
		`cfg := getEnvironment()`,
		`v := GetEnv(key, def)`,
		`name := getEnv("user_name")`,
		`environment := loadConfig("APP")`,
	} {
		cf := &CodeFacts{}
		extractFacts(cf, "go", "f", line+"\n", map[string]bool{})
		if len(cf.EnvVars) != 0 {
			t.Errorf("%s terbaca sebagai env: %v", line, cf.EnvVars)
		}
	}
}

// notes-app-back-end (Dicoding): Hapi.server({ port: 5000, host: 'localhost' }) multi-baris.
func TestNodeHardcodedHost(t *testing.T) {
	src := `const Hapi = require('@hapi/hapi');
const routes = require('./routes');

const init = async () => {
  const server = Hapi.server({
    port: 5000,
    host: 'localhost',  // Jika ingin mengakses dari jaringan lain, gunakan '0.0.0.0'
    routes: {
      cors: {
        origin: ['*'],
      },
    },
  });

  server.route(routes);
  await server.start();
};
`
	cf := &CodeFacts{}
	extractFacts(cf, "node", "src/server.js", src, map[string]bool{})
	if cf.Port != 5000 {
		t.Errorf("port = %d, mau 5000", cf.Port)
	}
	h := cf.HardHost
	if h == nil || h.File != "src/server.js" || h.Line != 7 || h.Host != "localhost" || h.Code != "host: 'localhost'," {
		t.Fatalf("hardHost = %+v", h)
	}

	for _, c := range []struct {
		src  string
		port int
		host string
	}{
		{"app.listen(3000, '127.0.0.1', () => {})", 3000, "127.0.0.1"},
		{"await fastify.listen({ port: 8081, host: 'localhost' })", 8081, "localhost"},
		{"const server = Hapi.server({\n  port: process.env.PORT || 9000,\n  host: process.env.HOST || 'localhost',\n});", 9000, ""},
		{"const server = Hapi.server({ port: 5000, host: '0.0.0.0' });", 5000, ""},
		// "host:" di objek lain (koneksi database) bukan alamat listen.
		{"const db = new Pool({\n  host: 'localhost',\n  port: 5432,\n});\napp.listen(3000);", 3000, ""},
	} {
		cf := &CodeFacts{}
		extractFacts(cf, "node", "a.js", c.src+"\n", map[string]bool{})
		got := ""
		if cf.HardHost != nil {
			got = cf.HardHost.Host
		}
		if cf.Port != c.port || got != c.host {
			t.Errorf("%q: port=%d host=%q, mau %d %q", c.src, cf.Port, got, c.port, c.host)
		}
	}
}

func TestPickEnvScanFiles(t *testing.T) {
	files := map[string]bool{
		"main.go": true, "app/ws/messaging.go": true, "pkg/database/setup.go": true,
		"pkg/env/env_test.go": true, "vendor/x/y.go": true, "README.md": true, "views/index.html": true,
	}
	st := newStack()
	st.Runtime = "go"
	got := strings.Join(pickEnvScanFiles(&st, files, []string{"main.go"}), ",")
	if got != "app/ws/messaging.go,pkg/database/setup.go" {
		t.Errorf("pickEnvScanFiles = %s", got)
	}
}
