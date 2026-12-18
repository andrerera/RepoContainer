package validator

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Banyak repositori memanggil backend lewat alamat yang di-hardcode di kode frontend, mis.
// XMLHttpRequest ke "http://localhost:10001/register". Demo RepoContainer memakai port host
// acak, sehingga halaman tampil tetapi form/API-nya diam saja (permintaan ke localhost:10001
// tidak sampai ke mana pun). Jika port itu milik salah satu service dan masih kosong di host,
// demo dipasang di port yang sama; jika tidak bisa, pengguna diberi tahu dengan jelas.

// localRef: satu alamat localhost yang di-hardcode di kode frontend.
type localRef struct {
	URL  string // mis. http://localhost:10001
	Port string
	File string // relatif root repo
	Line int
}

var (
	frontendLocalRe = regexp.MustCompile(`(?i)\bhttps?://(?:localhost|127\.0\.0\.1):(\d{2,5})\b`)
	// File JS/TS yang berisi tanda-tanda server (Express, http.createServer, listen) adalah
	// backend: "localhost:PORT" di sana biasanya log atau header CORS, bukan panggilan dari browser.
	serverMarkerRe = regexp.MustCompile(`\.listen\(|createServer\(|require\(\s*['"](?:express|koa|fastify|@hapi/hapi|http)['"]\s*\)|from\s+['"](?:express|koa|fastify|@hapi/hapi|node:http|http)['"]`)
	// Variabel env yang ikut dibundel ke kode browser.
	publicEnvRe = regexp.MustCompile(`^\s*(?:export\s+)?(?:VITE_|REACT_APP_|NEXT_PUBLIC_|VUE_APP_|NUXT_PUBLIC_|PUBLIC_|EXPO_PUBLIC_|NG_APP_)\w*\s*=`)
)

var (
	localScanSkipDirs = map[string]bool{"node_modules": true, ".git": true, "vendor": true, "venv": true, ".venv": true,
		"__pycache__": true, "target": true, ".next": true, ".nuxt": true, "coverage": true, "test": true, "tests": true,
		"__tests__": true, "e2e": true, "cypress": true, "playwright": true, "spec": true, "docs": true, ".rc-run.bake": true}
	localScanMarkup = map[string]bool{".html": true, ".htm": true, ".vue": true, ".svelte": true, ".jsx": true, ".tsx": true,
		".ejs": true, ".hbs": true, ".pug": true, ".astro": true, ".njk": true}
	localScanScript = map[string]bool{".js": true, ".mjs": true, ".cjs": true, ".ts": true}
)

const (
	maxLocalRefs   = 20
	maxLocalScanSz = 512 << 10
)

// findLocalRefs mencari alamat http://localhost:PORT / 127.0.0.1:PORT yang di-hardcode di
// kode yang berjalan di browser (HTML/template/komponen, JS frontend, env publik).
func findLocalRefs(src string) []localRef {
	var out []localRef
	filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(out) >= maxLocalRefs {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != src && localScanSkipDirs[strings.ToLower(name)] {
				return filepath.SkipDir
			}
			return nil
		}
		lower := strings.ToLower(name)
		ext := filepath.Ext(lower)
		isEnv := strings.HasPrefix(lower, ".env")
		if !isEnv && !localScanMarkup[ext] && !localScanScript[ext] {
			return nil
		}
		for _, bad := range []string{".config.", ".test.", ".spec.", ".stories.", ".d.ts", ".min."} {
			if strings.Contains(lower, bad) {
				return nil
			}
		}
		if strings.HasPrefix(lower, ".rc-run") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxLocalScanSz {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		content := string(b)
		if !frontendLocalRe.MatchString(content) {
			return nil
		}
		if localScanScript[ext] && serverMarkerRe.MatchString(content) {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		for i, line := range strings.Split(content, "\n") {
			if isEnv && !publicEnvRe.MatchString(line) {
				continue
			}
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") ||
				strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "<!--") || strings.Contains(t, "console.log") {
				continue
			}
			for _, m := range frontendLocalRe.FindAllStringSubmatch(line, -1) {
				out = append(out, localRef{URL: m[0], Port: m[1], File: rel, Line: i + 1})
				if len(out) >= maxLocalRefs {
					return nil
				}
			}
		}
		return nil
	})
	return out
}

// pinTarget: service yang bisa dipasang di port host tetap.
type pinTarget struct {
	Name          string   // nama service compose ("" pada mode docker run)
	ContainerPort string   // port aplikasi di dalam container
	HostPorts     []string // port host yang ditulis di compose (mis. "10001" dari "10001:10001")
}

// portPin: hasil pencocokan satu port hardcode.
type portPin struct {
	Port    string
	Service string // "" = mode docker run
	Target  string // port container
	Refs    []localRef
	Matched bool // ada service yang cocok
}

// planPortPins mencocokkan port yang di-hardcode dengan service: port container sama, atau
// compose memang memetakan port host itu ke service tersebut. Urutan hasil mengikuti port.
func planPortPins(refs []localRef, targets []pinTarget) []portPin {
	byPort := map[string][]localRef{}
	for _, r := range refs {
		byPort[r.Port] = append(byPort[r.Port], r)
	}
	var ports []string
	for p := range byPort {
		ports = append(ports, p)
	}
	sort.Strings(ports)
	var out []portPin
	used := map[string]bool{} // satu service hanya dipasang di satu port tetap
	for _, p := range ports {
		pin := portPin{Port: p, Refs: byPort[p]}
		// Pemetaan host di compose adalah niat penulis repo: utamakan itu.
		for pass := 0; pass < 2 && !pin.Matched; pass++ {
			for _, t := range targets {
				if used[t.Name] || t.ContainerPort == "" {
					continue
				}
				ok := pass == 0 && contains(t.HostPorts, p) || pass == 1 && t.ContainerPort == p
				if ok {
					pin.Service, pin.Target, pin.Matched = t.Name, t.ContainerPort, true
					used[t.Name] = true
					break
				}
			}
		}
		out = append(out, pin)
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// composeHostPorts: port host yang dipetakan di blok service compose ("10001:10001" → 10001).
func composeHostPorts(block string) []string {
	var out []string
	for _, p := range strings.Split(composePorts(block), ", ") {
		host := strings.SplitN(p, " → ", 2)[0]
		if host != "" && host != "acak" {
			out = append(out, host)
		}
	}
	return out
}

// refList: "src/a.html:31, src/b.html:30" (maks. 3 lokasi).
func refList(refs []localRef) string {
	var parts []string
	for i, r := range refs {
		if i == 3 {
			parts = append(parts, fmt.Sprintf("+%d lainnya", len(refs)-3))
			break
		}
		parts = append(parts, fmt.Sprintf("%s:%d", r.File, r.Line))
	}
	return strings.Join(parts, ", ")
}

// hostPortUser: container lain yang sudah memakai port host ini ("" = kosong menurut Docker).
func hostPortUser(port string) string {
	out, err := exec.Command("docker", "ps", "--filter", "publish="+port, "--format", "{{.Names}}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
}

// portBindError: docker run / compose up gagal karena port host sudah dipakai proses lain.
func portBindError(out string) bool {
	l := strings.ToLower(out)
	return strings.Contains(l, "port is already allocated") || strings.Contains(l, "address already in use") ||
		strings.Contains(l, "ports are not available") || strings.Contains(l, "only one usage of each socket address")
}

// localPublicHost: link demo dibuka di komputer yang sama dengan Docker, sehingga
// "localhost:PORT" di browser pengguna memang menunjuk ke demo.
func (v *Validator) localPublicHost() bool {
	h := strings.ToLower(v.cfg.RunPublicHost)
	return h == "localhost" || h == "127.0.0.1"
}

// choosePins memutuskan port tetap yang benar-benar dipakai. Hasil: service → port host,
// dan catatan untuk pengguna tentang setiap alamat hardcode.
func (v *Validator) choosePins(pins []portPin, label func(service string) string) (map[string]string, []string) {
	fixed := map[string]string{}
	var notes []string
	for _, p := range pins {
		where := refList(p.Refs)
		url := p.Refs[0].URL
		switch {
		case !p.Matched:
			notes = append(notes, fmt.Sprintf("Kode frontend memanggil %s secara hardcode (%s), tetapi tidak ada service "+
				"yang mendengarkan port %s, jadi fitur yang memanggil alamat itu tidak akan jalan di demo.", url, where, p.Port))
		case !v.localPublicHost():
			notes = append(notes, fmt.Sprintf("Kode frontend memanggil %s secara hardcode (%s). Link demo memakai host %s, "+
				"sehingga alamat localhost itu menunjuk ke komputer pengguna, bukan ke demo: fitur yang memanggilnya tidak "+
				"akan jalan. Ganti dengan path relatif (mis. /api/…) atau base URL dari env.", url, where, v.cfg.RunPublicHost))
		default:
			if user := hostPortUser(p.Port); user != "" {
				notes = append(notes, fmt.Sprintf("Kode frontend memanggil %s secara hardcode (%s), tetapi port %s di host "+
					"sedang dipakai container %s. Demo memakai port acak, jadi fitur yang memanggil alamat itu (form/API) "+
					"tidak akan jalan; hentikan pemakai port itu lalu uji ulang, atau ganti dengan path relatif.",
					url, where, p.Port, user))
				continue
			}
			fixed[p.Service] = p.Port
			notes = append(notes, pinNote(p, label(p.Service)))
		}
	}
	return fixed, notes
}

func pinNote(p portPin, svc string) string {
	return fmt.Sprintf("Kode frontend memanggil %s secara hardcode (%s), jadi %s dipasang di port %s (bukan port acak) "+
		"agar fitur yang memanggil alamat itu jalan. Saat menjalankan sendiri, buka aplikasi di localhost:%s "+
		"(ports \"%s:%s\"). Lebih baik kodenya memakai path relatif (mis. /api/…) atau base URL dari env.",
		p.Refs[0].URL, refList(p.Refs), svc, p.Port, p.Port, p.Port, p.Target)
}

// pinBusyNote: port tetap ternyata dipakai proses di luar Docker; demo pindah ke port acak.
func pinBusyNote(port string) string {
	return fmt.Sprintf("Kode frontend memanggil localhost:%s secara hardcode, tetapi port %s di host sedang dipakai "+
		"program lain, jadi demo dipindah ke port acak: fitur yang memanggil alamat itu (form/API) tidak akan jalan. "+
		"Hentikan program itu lalu uji ulang, atau ganti dengan path relatif.", port, port)
}

// replacePinNote mengganti catatan "dipasang di port X" dengan catatan port sibuk.
func replacePinNote(notes []string, port string) []string {
	marker := "dipasang di port " + port + " "
	out := make([]string, 0, len(notes))
	for _, n := range notes {
		if strings.Contains(n, marker) {
			n = pinBusyNote(port)
		}
		out = append(out, n)
	}
	return out
}
