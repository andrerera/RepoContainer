package analyzer

import (
	"testing"
)

func TestLanguagesLikeGitHub(t *testing.T) {
	// Kasus nyata: package-lock.json 228 KB membuat JSON tampil 86%.
	langs := map[string]*LangStat{}
	add := func(p string, size int64) {
		li, ok := langOf(p)
		if !ok {
			return
		}
		if langs[li.Name] == nil {
			langs[li.Name] = &LangStat{Name: li.Name, Programming: li.Programming}
		}
		langs[li.Name].Files++
		langs[li.Name].Bytes += size
	}
	add("package-lock.json", 228582)
	add("package.json", 543)
	add("tsconfig.json", 666)
	add("README.md", 5214)
	add(".github/workflows/deploy.yml", 900)
	add("app/page.tsx", 9000)
	add("app/layout.tsx", 1200)
	add("app/globals.css", 300)
	add("eslint.config.mjs", 458)
	out, primary := summarizeLanguages(langs, true)
	if primary != "TypeScript" {
		t.Fatalf("primary = %s", primary)
	}
	for _, l := range out {
		if l.Name == "JSON" || l.Name == "Markdown" || l.Name == "YAML" {
			t.Fatalf("%s tidak boleh dihitung: %+v", l.Name, out)
		}
	}
	if out[0].Name != "TypeScript" || out[0].Percent < 85 {
		t.Fatalf("TypeScript harus dominan: %+v", out)
	}
	// Repositori tanpa kode tetap menampilkan sesuatu.
	docs := map[string]*LangStat{"Markdown": {Name: "Markdown", Files: 3, Bytes: 900}}
	if out, _ := summarizeLanguages(docs, true); len(out) != 1 || out[0].Percent != 100 {
		t.Fatalf("repo dokumentasi: %+v", out)
	}
}

func TestBuildBasePath(t *testing.T) {
	cases := []struct {
		file, content, bp, env string
		export                 bool
	}{
		{"next.config.ts", "const nextConfig = {\n  output: 'export',\n  basePath: '/gfbs3-portfolio-demo',\n  images: { unoptimized: true },\n};", "/gfbs3-portfolio-demo", "", true},
		{"next.config.mjs", "export default {\n  basePath: process.env.NEXT_PUBLIC_BASE_PATH || \"/repo/\",\n}", "/repo", "NEXT_PUBLIC_BASE_PATH", false},
		{"next.config.js", "module.exports = { basePath: isProd ? `/site` : '' }", "/site", "", false},
		{"next.config.js", "module.exports = {\n  // basePath: '/lama',\n  reactStrictMode: true }", "", "", false},
		{"vite.config.ts", "export default defineConfig({\n  base: '/my-app/',\n  plugins: [react()],\n})", "/my-app", "", false},
		{"vite.config.ts", "export default defineConfig({ base: './' })", "", "", false},
		{"vue.config.js", "module.exports = { publicPath: process.env.NODE_ENV === 'production' ? '/vue-app/' : '/' }", "/vue-app", "", false},
	}
	for _, c := range cases {
		bp, env, export := buildBasePath(c.file, c.content)
		if bp != c.bp || env != c.env || export != c.export {
			t.Errorf("%s %q → bp=%q env=%q export=%v", c.file, c.content, bp, env, export)
		}
	}
	for in, want := range map[string]string{
		"https://user.github.io/my-repo": "/my-repo", "https://user.github.io/my-repo/": "/my-repo",
		"https://example.com": "", ".": "", "/sub": "/sub",
	} {
		if got := homepageBasePath(in); got != want {
			t.Errorf("homepage %q → %q, mau %q", in, got, want)
		}
	}
}

func TestNextExportStack(t *testing.T) {
	a := build(t, []string{"package.json", "package-lock.json", "next.config.ts", "app/page.tsx"}, map[string]string{
		"package.json":   `{"name":"portfolio","scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16.2.3","react":"19"}}`,
		"next.config.ts": "const c = { output: 'export', basePath: '/gfbs3-portfolio-demo' }; export default c;",
	})
	s := a.Stack
	if !s.StaticSite || s.OutputDir != "out" || s.Port != 80 || s.Info["basePath"] != "/gfbs3-portfolio-demo" {
		t.Fatalf("stack = %+v", s)
	}
}
