// Package analyzer mengekstrak struktur file, mendeteksi bahasa, membaca file
// dependency, lalu menyimpulkan "stack" aplikasi sebuah repositori.
package analyzer

import (
	"context"
	"path"
	"sort"
	"strings"
	"sync"

	"repocontainer/internal/repo"
)

// Analysis adalah ringkasan lengkap hasil analisis sebuah repositori.
type Analysis struct {
	Repo                RepoInfo   `json:"repo"`
	Stats               Stats      `json:"stats"`
	Languages           []LangStat `json:"languages"`
	PrimaryLanguage     string     `json:"primaryLanguage"`
	Stack               Stack      `json:"stack"`
	Components          []Stack    `json:"components"` // terisi jika monorepo multi-komponen
	DependencyFiles     []DepFile  `json:"dependencyFiles"`
	ExistingDockerFiles []string   `json:"existingDockerFiles"`
	Tree                string     `json:"tree"`
	Warnings            []string   `json:"warnings"`
}

type RepoInfo struct {
	Provider    string `json:"provider"`
	Host        string `json:"host"`
	FullName    string `json:"fullName"`
	Name        string `json:"name"`
	Branch      string `json:"branch"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Stars       int    `json:"stars"`
	Truncated   bool   `json:"truncated"`
}

type Stats struct {
	Files      int   `json:"files"`
	Dirs       int   `json:"dirs"`
	TotalBytes int64 `json:"totalBytes"`
	SizeKnown  bool  `json:"sizeKnown"`
}

type LangStat struct {
	Name        string  `json:"name"`
	Files       int     `json:"files"`
	Bytes       int64   `json:"bytes"`
	Percent     float64 `json:"percent"`
	Programming bool    `json:"programming"`
}

const (
	maxDepFiles   = 25
	maxDepDepth   = 3 // folder: 0 = root, maks 3 level
	maxFileBytes  = 256 << 10
	excerptLength = 3000
	maxTreeLines  = 400
)

// Analyze menjalankan seluruh proses analisis untuk repositori yang sudah di-Load.
func Analyze(ctx context.Context, c *repo.Client, r *repo.Repo) *Analysis {
	a := &Analysis{
		Repo: RepoInfo{
			Provider: r.Provider, Host: r.Host, FullName: r.FullName(), Name: r.Name, Branch: r.Branch,
			URL: r.WebURL, Description: r.Description, Stars: r.Stars, Truncated: r.Truncated,
		},
		DependencyFiles:     []DepFile{},
		Components:          []Stack{},
		ExistingDockerFiles: []string{},
		Warnings:            []string{},
	}
	if r.Truncated {
		a.Warnings = append(a.Warnings, "Repositori sangat besar: daftar file dari API terpotong, hasil analisis mungkin tidak lengkap.")
	}

	files := map[string]bool{}
	langs := map[string]*LangStat{}
	var depPaths []string

	for _, e := range r.Entries {
		if isIgnored(e.Path) {
			continue
		}
		if e.Type == "tree" {
			a.Stats.Dirs++
			continue
		}
		a.Stats.Files++
		a.Stats.TotalBytes += e.Size
		if e.Size > 0 {
			a.Stats.SizeKnown = true
		}
		files[e.Path] = true

		if li, ok := langOf(e.Path); ok {
			ls := langs[li.Name]
			if ls == nil {
				ls = &LangStat{Name: li.Name, Programming: li.Programming}
				langs[li.Name] = ls
			}
			ls.Files++
			ls.Bytes += e.Size
		}
		if _, _, ok := depKind(e.Path); ok && depth(e.Path) <= maxDepDepth {
			depPaths = append(depPaths, e.Path)
		}
		base := strings.ToLower(path.Base(e.Path))
		if base == "dockerfile" || strings.HasPrefix(base, "dockerfile.") || strings.HasPrefix(base, "docker-compose") || strings.HasPrefix(base, "compose.y") {
			a.ExistingDockerFiles = append(a.ExistingDockerFiles, e.Path)
		}
	}

	a.Languages, a.PrimaryLanguage = summarizeLanguages(langs, a.Stats.SizeKnown)
	a.DependencyFiles = readDeps(ctx, c, r, depPaths)
	a.Stack, a.Components = inferStacks(a, files)
	applyCodePorts(ctx, c, r, a)
	applyCodeFacts(ctx, c, r, a, files)
	a.Tree = renderTree(r.Entries)

	if len(a.Components) > 1 {
		names := make([]string, len(a.Components))
		for i, c := range a.Components {
			names[i] = c.AppDir + " (" + c.Runtime + ")"
		}
		a.Warnings = append(a.Warnings, "Monorepo terdeteksi dengan "+itoa(len(names))+" komponen: "+strings.Join(names, ", ")+". Setiap komponen mendapat Dockerfile sendiri.")
	}
	if n := a.Stack.Info["goMains"]; n != "" && len(a.Components) < 2 {
		a.Warnings = append(a.Warnings, "Repositori berisi "+n+" program Go (package main). Yang di-build: "+a.Stack.Entrypoint+
			". Untuk program lain, ganti path di perintah go build pada Dockerfile.")
	}
	for _, st := range append([]Stack{a.Stack}, a.Components...) {
		if out := st.Info["outDirOutside"]; out != "" {
			a.Warnings = append(a.Warnings, "Build frontend di "+defaultStr(st.AppDir, "root")+"/ menulis hasilnya ke "+out+
				"/ (di luar foldernya sendiri), jadi kemungkinan besar frontend disajikan oleh komponen lain. Dockerfile frontend menyalin output dari path tersebut.")
			break
		}
	}
	for _, d := range a.DependencyFiles {
		if d.Kind == ".gitmodules" && d.Info["paths"] != "" {
			a.Warnings = append(a.Warnings, "Repositori memakai git submodule: "+strings.ReplaceAll(d.Info["paths"], ",", ", ")+
				". Isinya tidak ikut di arsip source/build context; Dockerfile tidak boleh bergantung padanya kecuali di-clone saat build.")
		}
	}
	if n := len(a.ExistingDockerFiles); n > 0 {
		shown := a.ExistingDockerFiles
		more := ""
		if n > 4 {
			shown, more = shown[:4], " dan "+itoa(n-4)+" lainnya"
		}
		a.Warnings = append(a.Warnings, "Repositori sudah memiliki file Docker: "+strings.Join(shown, ", ")+more+". Hasil generate bisa dipakai sebagai pembanding.")
	}
	if a.Stack.Runtime == "" {
		a.Warnings = append(a.Warnings, "Stack aplikasi tidak dapat dikenali dengan pasti; Dockerfile yang dihasilkan perlu disesuaikan manual.")
	}
	return a
}

func depth(p string) int { return strings.Count(p, "/") }

func summarizeLanguages(langs map[string]*LangStat, sizeKnown bool) ([]LangStat, string) {
	var total int64
	out := make([]LangStat, 0, len(langs))
	for _, l := range langs {
		if !nonCodeLangs[l.Name] {
			out = append(out, *l)
		}
	}
	if len(out) == 0 { // repositori tanpa kode (mis. hanya dokumentasi/konfigurasi): tampilkan semuanya
		for _, l := range langs {
			out = append(out, *l)
		}
	}
	weight := func(l LangStat) int64 {
		if sizeKnown {
			return l.Bytes
		}
		return int64(l.Files)
	}
	for _, l := range out {
		total += weight(l)
	}
	for i := range out {
		if total > 0 {
			out[i].Percent = float64(weight(out[i])) * 100 / float64(total)
		}
	}
	sort.Slice(out, func(i, j int) bool { return weight(out[i]) > weight(out[j]) })

	primary := ""
	for _, l := range out {
		if l.Programming {
			primary = l.Name
			break
		}
	}
	if primary == "" && len(out) > 0 {
		primary = out[0].Name
	}
	return out, primary
}

// readDeps membaca file dependency secara paralel (paling dangkal didahulukan).
func readDeps(ctx context.Context, c *repo.Client, r *repo.Repo, paths []string) []DepFile {
	sort.SliceStable(paths, func(i, j int) bool {
		if depth(paths[i]) != depth(paths[j]) {
			return depth(paths[i]) < depth(paths[j])
		}
		return paths[i] < paths[j]
	})
	if len(paths) > maxDepFiles {
		paths = paths[:maxDepFiles]
	}
	out := make([]DepFile, len(paths))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for i, p := range paths {
		kind, runtime, _ := depKind(p)
		out[i] = DepFile{Path: p, Kind: kind, Runtime: runtime}
		wg.Add(1)
		go func(d *DepFile) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			content, err := c.ReadFile(ctx, r, d.Path, maxFileBytes)
			if err != nil {
				d.Info = map[string]string{"readError": err.Error()}
				return
			}
			parseDep(d, content)
			ex := content
			if len(ex) > excerptLength {
				ex = ex[:excerptLength] + "\n... (dipotong)"
			}
			d.Excerpt = ex
		}(&out[i])
	}
	wg.Wait()
	return out
}

// renderTree membuat representasi teks pohon folder (dibatasi maxTreeLines).
func renderTree(entries []repo.Entry) string {
	paths := make([]repo.Entry, 0, len(entries))
	for _, e := range entries {
		if isIgnored(e.Path) {
			continue
		}
		paths = append(paths, e)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].Path < paths[j].Path })

	var b strings.Builder
	lines := 0
	for _, e := range paths {
		if lines >= maxTreeLines {
			b.WriteString("... (" + itoa(len(paths)-lines) + " entri lainnya tidak ditampilkan)\n")
			break
		}
		d := depth(e.Path)
		name := path.Base(e.Path)
		if e.Type == "tree" {
			name += "/"
		}
		b.WriteString(strings.Repeat("  ", d) + name + "\n")
		lines++
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}
