package validator

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Env untuk uji jalan diambil dari file contoh yang ada di repositori / hasil generate
// (.env.example, .env.sample, .env). Variabel yang wajib tetapi kosong diisi nilai demo.
// Env milik RepoContainer sendiri (API key, token) TIDAK pernah diteruskan ke container.

var envFiles = []string{".env.example", ".env.sample", ".env.template", ".env"}

var secretKeyRe = regexp.MustCompile(`(?i)SECRET|PASSWORD|PASSWD|PASS$|PASS_|PWD|TOKEN|_KEY$|^KEY$|SALT`)

// placeholderRe mengenali nilai contoh yang sering sengaja ditolak aplikasi (mis. "changethis").
var placeholderRe = regexp.MustCompile(`(?i)^(?:change[-_ ]?(?:this|me|it)|replace[-_ ]?me|your[-_ ].*|<.*>|x{3,}|todo|secret|password|example|insecure.*|dummy)$`)

const (
	demoPrefix = "rc-demo-"
	demoValue  = "repocontainer-demo" // nilai demo untuk variabel wajib yang bukan secret
)

// demoSecret membuat nilai secret acak untuk demo (bukan rahasia sungguhan).
func demoSecret() string { return demoPrefix + randomID() + randomID() }

// needsDemoSecret: variabel secret yang kosong atau berisi placeholder.
// Password kosong untuk layanan infrastruktur (DB_PASSWORD=, REDIS_PASSWORD=, AWS_SECRET…=)
// biasanya memang berarti "tanpa password / tidak dipakai"; mengisinya justru membuat
// koneksi ke layanan pendukung gagal.
var infraSecretRe = regexp.MustCompile(`(?i)^(DB|DATABASE|POSTGRES|PG|MYSQL|MARIADB|MONGO|REDIS|RABBIT|AMQP|MEMCACHED|SMTP|MAIL|AWS|S3|PUSHER|MINIO)`)

func needsDemoSecret(k, v string) bool {
	v = strings.TrimSpace(v)
	if !secretKeyRe.MatchString(k) {
		return false
	}
	if v == "" {
		return !infraSecretRe.MatchString(k)
	}
	return placeholderRe.MatchString(v)
}

// loadEnvFile membaca KEY=VALUE sederhana. Kutip di sekeliling nilai dibuang.
func loadEnvFile(file string) map[string]string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !validEnvKey(k) {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i]) // komentar di akhir baris
		}
		out[k] = v
	}
	return out
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvKey(k string) bool { return envKeyRe.MatchString(k) }

// collectEnv menggabungkan file env dari root lalu folder-folder tambahan (urutan
// prioritas naik: .env.example < .env.sample < .env.template < .env; folder belakangan menang).
func collectEnv(src string, dirs ...string) map[string]string {
	out := map[string]string{}
	seen := map[string]bool{}
	for _, d := range append([]string{"."}, dirs...) {
		d = filepath.Clean(filepath.FromSlash(d))
		if seen[d] {
			continue
		}
		seen[d] = true
		for _, name := range envFiles {
			for k, v := range loadEnvFile(filepath.Join(src, d, name)) {
				out[k] = v
			}
		}
	}
	return out
}

// fillEnv mengisi variabel yang wajib (required) tetapi kosong, serta secret yang kosong
// atau masih placeholder, dengan nilai demo. Mengembalikan daftar variabel yang diisi.
func fillEnv(env map[string]string, required []string) []string {
	var filled []string
	set := func(k string) {
		if secretKeyRe.MatchString(k) {
			env[k] = demoSecret()
		} else {
			env[k] = demoValue
		}
		filled = append(filled, k)
	}
	for _, k := range required {
		if strings.TrimSpace(env[k]) == "" {
			set(k)
		}
	}
	for k, v := range env {
		if needsDemoSecret(k, v) && !containsStr(filled, k) {
			set(k)
		}
	}
	sort.Strings(filled)
	return filled
}

// writeEnvFile menulis env dalam format --env-file Docker (KEY=VALUE, tanpa kutip).
// Nilai multi-baris dilewati karena tidak didukung format ini.
func writeEnvFile(file string, env map[string]string) error {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		if strings.ContainsAny(env[k], "\n\r") {
			continue
		}
		b.WriteString(k + "=" + env[k] + "\n")
	}
	return os.WriteFile(file, []byte(b.String()), 0o600)
}

// backingKinds memetakan jenis layanan → penanda pada nama image compose.
var backingKinds = []struct{ kind, image string }{
	{"postgres", "postgres"}, {"postgres", "postgis"}, {"mysql", "mysql"}, {"mysql", "mariadb"},
	{"redis", "redis"}, {"redis", "valkey"}, {"mongo", "mongo"}, {"rabbitmq", "rabbitmq"},
}

// backingHosts: jenis layanan → nama service compose yang menyediakannya (dari image).
func backingHosts(content string) map[string]string {
	out := map[string]string{}
	for _, s := range parseServices(content) {
		if s.Build {
			continue
		}
		m := composeImageRe.FindStringSubmatch(serviceBlock(content, s.Name))
		if m == nil {
			continue
		}
		img := strings.ToLower(m[1])
		for _, bk := range backingKinds {
			if _, taken := out[bk.kind]; !taken && strings.Contains(img, bk.image) {
				out[bk.kind] = s.Name
			}
		}
	}
	return out
}

var (
	localURLRe  = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*)://([^@/]*@)?(localhost|127\.0\.0\.1)([:/?]|$)`)
	hostKeyRe   = regexp.MustCompile(`(?i)^(POSTGRES|PG|DB|DATABASE|MYSQL|MARIADB|REDIS|CACHE|MONGO|MONGODB|RABBITMQ|AMQP)_?(HOST|SERVER|HOSTNAME)$`)
	keyKindHint = map[string]string{"POSTGRES": "postgres", "PG": "postgres", "MYSQL": "mysql", "MARIADB": "mysql",
		"REDIS": "redis", "CACHE": "redis", "MONGO": "mongo", "MONGODB": "mongo", "RABBITMQ": "rabbitmq", "AMQP": "rabbitmq"}
)

// schemeKind memetakan skema URL (postgresql+psycopg, redis, mongodb+srv, …) ke jenis layanan.
func schemeKind(scheme string) string {
	s := strings.ToLower(scheme)
	switch {
	case strings.HasPrefix(s, "postgres"):
		return "postgres"
	case strings.HasPrefix(s, "mysql"), strings.HasPrefix(s, "mariadb"):
		return "mysql"
	case strings.HasPrefix(s, "redis"), strings.HasPrefix(s, "rediss"):
		return "redis"
	case strings.HasPrefix(s, "mongodb"):
		return "mongo"
	case strings.HasPrefix(s, "amqp"):
		return "rabbitmq"
	}
	return ""
}

// redirectLocalhost mengganti host localhost/127.0.0.1 pada URL koneksi (atau variabel
// *_HOST) dengan nama service compose yang sesuai. svc kosong = tidak diubah.
func redirectLocalhost(key, val string, hosts map[string]string) (string, string) {
	if m := localURLRe.FindStringSubmatchIndex(val); m != nil {
		kind := schemeKind(val[m[2]:m[3]])
		if svc := hosts[kind]; svc != "" {
			return val[:m[6]] + svc + val[m[7]:], svc
		}
		return val, ""
	}
	v := strings.TrimSpace(val)
	if (v == "localhost" || v == "127.0.0.1") && hostKeyRe.MatchString(key) {
		prefix := strings.ToUpper(hostKeyRe.FindStringSubmatch(key)[1])
		kind := keyKindHint[prefix]
		if kind == "" { // DB_HOST / DATABASE_HOST: database apa pun yang tersedia
			for _, k := range []string{"postgres", "mysql", "mongo"} {
				if hosts[k] != "" {
					kind = k
					break
				}
			}
		}
		if svc := hosts[kind]; svc != "" {
			return svc, svc
		}
	}
	return val, ""
}

// patchEnvFile mengganti nilai variabel tertentu di file .env yang sudah ada (baris lain
// dibiarkan apa adanya). Tidak melakukan apa-apa jika file tidak ada atau set kosong.
func patchEnvFile(file string, set map[string]string) {
	if len(set) == 0 {
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	done := map[string]bool{}
	for i, line := range lines {
		t := strings.TrimPrefix(strings.TrimSpace(line), "export ")
		k, _, ok := strings.Cut(t, "=")
		k = strings.TrimSpace(k)
		if v, want := set[k]; ok && want {
			lines[i] = k + "=" + v
			done[k] = true
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		if !done[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		lines = append(lines, k+"="+set[k])
	}
	os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// cleanCmdEnv adalah env minimal untuk perintah docker/compose: hanya yang dibutuhkan
// Docker CLI, tanpa rahasia RepoContainer (DEEPSEEK_API_KEY, GITHUB_TOKEN, ...).
func cleanCmdEnv(extra map[string]string) []string {
	var out []string
	for _, k := range []string{"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
