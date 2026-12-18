package validator

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"repocontainer/internal/generator"
)

// composeService adalah ringkasan satu service di docker-compose hasil generate.
type composeService struct {
	Name       string
	Build      bool   // punya blok build
	Context    string // build context relatif ke root repo
	Dockerfile string // path Dockerfile relatif ke root repo
}

// composeFile mengembalikan file docker-compose di root hasil generate (jika ada).
func composeFile(files []generator.File) *generator.File {
	for i, f := range files {
		switch strings.ToLower(f.Path) {
		case "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml":
			return &files[i]
		}
	}
	return nil
}

// parseServices membaca daftar service dari docker-compose. Parser ini sengaja
// sederhana (tanpa library YAML) dan hanya mengenali bentuk build yang umum:
//
//	build: ./backend
//
//	build:
//	  context: .
//	  dockerfile: backend/Dockerfile
//
// Service dengan context di luar repositori (mis. "../x") atau absolut diabaikan.
func parseServices(content string) []composeService {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []composeService
	inServices := false
	svcIndent := -1
	var cur *composeService
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	for i := 0; i < len(lines); i++ {
		ind, key, val := yamlLine(lines[i])
		if key == "" && val == "" {
			continue
		}
		if ind == 0 {
			flush()
			inServices = key == "services"
			svcIndent = -1
			continue
		}
		if !inServices {
			continue
		}
		if svcIndent < 0 {
			svcIndent = ind
		}
		if ind == svcIndent {
			flush()
			cur = &composeService{Name: key}
			continue
		}
		if cur == nil || key != "build" {
			continue
		}
		ctx, df := val, ""
		if val == "" {
			for j := i + 1; j < len(lines); j++ {
				ind2, k, v := yamlLine(lines[j])
				if k == "" && v == "" {
					continue
				}
				if ind2 <= ind {
					break
				}
				switch k {
				case "context":
					ctx = v
				case "dockerfile":
					df = v
				}
			}
		}
		if ctx == "" {
			ctx = "."
		}
		ctx = path.Clean(ctx)
		if path.IsAbs(ctx) || ctx == ".." || strings.HasPrefix(ctx, "../") || strings.Contains(ctx, "://") {
			continue
		}
		if df == "" {
			df = "Dockerfile"
		}
		dfPath := path.Clean(path.Join(ctx, df))
		if strings.HasPrefix(dfPath, "../") {
			continue
		}
		cur.Build, cur.Context, cur.Dockerfile = true, ctx, dfPath
	}
	flush()
	return out
}

// buildContexts memetakan path Dockerfile → build context dari docker-compose hasil generate.
func buildContexts(files []generator.File) map[string]string {
	out := map[string]string{}
	if cf := composeFile(files); cf != nil {
		for _, s := range parseServices(cf.Content) {
			if s.Build {
				out[s.Dockerfile] = s.Context
			}
		}
	}
	return out
}

var envRefRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:?[?\-+])?[^}]*\}`)

// requiredEnv mengembalikan variabel ${VAR:?..} / ${VAR?..} yang wajib ada saat compose dijalankan.
func requiredEnv(content string) []string {
	set := map[string]bool{}
	for _, m := range envRefRe.FindAllStringSubmatch(content, -1) {
		if strings.Contains(m[2], "?") {
			set[m[1]] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// yamlLine mengembalikan indentasi, key, dan value (tanpa kutip/komentar) dari satu baris YAML.
func yamlLine(line string) (indent int, key, val string) {
	if i := strings.Index(line, " #"); i >= 0 {
		line = line[:i]
	}
	trimmed := strings.TrimLeft(line, " ")
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return 0, "", ""
	}
	indent = len(line) - len(trimmed)
	if strings.HasPrefix(trimmed, "- ") {
		return indent, "", strings.TrimSpace(trimmed[2:])
	}
	k, v, ok := strings.Cut(trimmed, ":")
	if !ok {
		return indent, "", strings.TrimSpace(trimmed)
	}
	v = strings.TrimSpace(v)
	v = strings.Trim(v, `"'`)
	return indent, strings.TrimSpace(k), v
}

// contextFor memilih build context untuk satu Dockerfile: dari compose jika ada,
// jika tidak, folder Dockerfile itu sendiri.
func contextFor(dockerfile string, contexts map[string]string) string {
	if c, ok := contexts[path.Clean(dockerfile)]; ok {
		return c
	}
	return path.Dir(dockerfile)
}
