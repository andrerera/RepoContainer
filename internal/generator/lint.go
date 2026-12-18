package generator

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"repocontainer/internal/analyzer"
)

var (
	fromRe   = regexp.MustCompile(`(?mi)^\s*FROM\s+(\S+)`)
	userRe   = regexp.MustCompile(`(?mi)^\s*USER\s+(\S+)`)
	exposeRe = regexp.MustCompile(`(?mi)^\s*EXPOSE\s+(\d+)`)
	cmdRe    = regexp.MustCompile(`(?mi)^\s*(CMD|ENTRYPOINT)\s+(.+)$`)
	addRe    = regexp.MustCompile(`(?mi)^\s*ADD\s+[^h]`)
	aptRe    = regexp.MustCompile(`(?i)apt-get install`)
)

// Lint memeriksa praktik terbaik dasar pada Dockerfile hasil generate.
// Mengembalikan daftar temuan (kosong = tidak ada masalah).
func Lint(files []File, stacks []analyzer.Stack) []string {
	out := []string{}
	for _, f := range files {
		if path.Base(f.Path) != "Dockerfile" {
			continue
		}
		var st analyzer.Stack
		dir := path.Dir(f.Path)
		for _, s := range stacks {
			if s.AppDir == dir || (s.AppDir == "" && dir == ".") {
				st = s
			}
		}
		c := f.Content
		froms := fromRe.FindAllStringSubmatch(c, -1)
		if len(froms) == 0 {
			out = append(out, f.Path+": tidak ada instruksi FROM")
			continue
		}
		for _, m := range froms {
			img := m[1]
			if strings.HasPrefix(img, "--") {
				continue
			}
			if strings.HasSuffix(img, ":latest") || (!strings.Contains(img, ":") && !strings.Contains(img, "@") && !isStageName(c, img)) {
				out = append(out, fmt.Sprintf("%s: image %q tidak memakai tag versi spesifik", f.Path, img))
			}
		}
		users := userRe.FindAllStringSubmatch(c, -1)
		if len(users) == 0 && !strings.Contains(c, "nginx") && !strings.Contains(c, "-apache") {
			out = append(out, f.Path+": tidak ada instruksi USER (container berjalan sebagai root)")
		} else if len(users) > 0 && (users[len(users)-1][1] == "root" || users[len(users)-1][1] == "0") {
			out = append(out, f.Path+": USER terakhir adalah root")
		}
		if st.Port > 0 && len(exposeRe.FindAllString(c, -1)) == 0 {
			out = append(out, fmt.Sprintf("%s: tidak ada EXPOSE (port terdeteksi %d)", f.Path, st.Port))
		}
		cmds := cmdRe.FindAllStringSubmatch(c, -1)
		if len(cmds) == 0 && !strings.Contains(c, "nginx") && !strings.Contains(c, "-apache") {
			out = append(out, f.Path+": tidak ada CMD/ENTRYPOINT")
		}
		for _, m := range cmds {
			if !strings.HasPrefix(strings.TrimSpace(m[2]), "[") {
				out = append(out, fmt.Sprintf("%s: %s memakai shell form; exec form (JSON array) lebih disarankan", f.Path, m[1]))
			}
		}
		if addRe.MatchString(c) {
			out = append(out, f.Path+": gunakan COPY alih-alih ADD untuk file lokal")
		}
		if aptRe.MatchString(c) && !strings.Contains(c, "rm -rf /var/lib/apt/lists") {
			out = append(out, f.Path+": apt-get install tanpa membersihkan /var/lib/apt/lists (image lebih besar)")
		}
	}
	return out
}

func isStageName(content, name string) bool {
	re := regexp.MustCompile(`(?mi)^\s*FROM\s+\S+\s+AS\s+` + regexp.QuoteMeta(name) + `\s*$`)
	return re.MatchString(content)
}
