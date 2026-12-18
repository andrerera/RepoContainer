package analyzer

import (
	"strings"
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

func TestParseLaunch(t *testing.T) {
	cases := map[string]Launch{
		"exec gunicorn -b :5000 --access-logfile - --error-logfile - microblog:app": {Port: 5000, Module: "microblog:app"},
		"web: gunicorn --bind=0.0.0.0:$PORT wsgi:application":                      {Module: "wsgi:application"},
		"uvicorn app.main:app --host 0.0.0.0 --port 8080":                          {Port: 8080, Module: "app.main:app"},
		"gunicorn -w 4 -b 0.0.0.0:8000 'app:create_app()'":                         {Port: 8000},
	}
	for line, want := range cases {
		l := parseLaunch("boot.sh", line)
		if l == nil || l.Port != want.Port || l.Module != want.Module {
			t.Errorf("%q → %+v", line, l)
		}
	}
	if parseLaunch("boot.sh", "flask db upgrade") != nil {
		t.Error("bukan perintah server")
	}
}

// microblog: app factory di microblog.py, server dijalankan boot.sh di port 5000, pin 2023.
func TestPythonMicroblogFacts(t *testing.T) {
	files := map[string]bool{"boot.sh": true, "microblog.py": true, "config.py": true, "app/__init__.py": true,
		"app/models.py": true, "requirements.txt": true}
	st := &Stack{Runtime: "python", Entrypoint: "app:app", StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000,
		Frameworks: []string{"Flask"}}
	paths := pickCodeFiles(st, files)
	for _, want := range []string{"boot.sh", "microblog.py", "app/__init__.py"} {
		if !containsStr(paths, want) {
			t.Fatalf("%s harus dibaca: %v", want, paths)
		}
	}
	cf := &CodeFacts{}
	seen := map[string]bool{}
	extractFacts(cf, "python", "app/__init__.py", "def create_app(config_class=Config):\n    app = Flask(__name__)\n    return app\n", seen)
	extractFacts(cf, "python", "Procfile", "web: flask db upgrade; flask translate compile; gunicorn microblog:app\n", seen)
	if cf.Launch == nil || cf.Launch.Port != 0 {
		t.Fatalf("Procfile launch = %+v", cf.Launch)
	}
	extractFacts(cf, "python", "boot.sh", "#!/bin/bash\nflask db upgrade\nexec gunicorn -b :5000 --access-logfile - microblog:app\n", seen)
	extractFacts(cf, "python", "microblog.py", "from app import create_app, db\napp = create_app()\n", seen)
	cf.Files = paths
	if cf.appFile != "microblog.py" || cf.appVar != "app" {
		t.Fatalf("app = %s %s", cf.appFile, cf.appVar)
	}
	applyPythonEntry(st, cf, files)
	if st.Port != 5000 || st.Entrypoint != "microblog:app" || !strings.HasPrefix(st.StartCommand, "gunicorn -b :5000") {
		t.Fatalf("stack = %+v", st)
	}

	// Hanya Procfile (tanpa port): modul diikuti, bind 0.0.0.0 dari tebakan tetap dipakai.
	st3 := &Stack{Runtime: "python", Entrypoint: "app:app", StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000}
	cf.Launch = &Launch{File: "Procfile", Command: "gunicorn microblog:app", Module: "microblog:app"}
	applyPythonEntry(st3, cf, files)
	if st3.Entrypoint != "microblog:app" || st3.StartCommand != "gunicorn --bind 0.0.0.0:8000 microblog:app" || st3.Port != 8000 {
		t.Fatalf("stack3 = %+v", st3)
	}

	// Tanpa skrip start: modul app (paket tanpa objek app) diganti ke microblog:app.
	st2 := &Stack{Runtime: "python", Entrypoint: "app:app", StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000}
	cf.Launch = nil
	applyPythonEntry(st2, cf, files)
	if st2.Entrypoint != "microblog:app" || st2.StartCommand != "gunicorn --bind 0.0.0.0:8000 microblog:app" {
		t.Fatalf("stack2 = %+v", st2)
	}
}

func TestPickCodeFilesGoRootMain(t *testing.T) {
	files := map[string]bool{"hello.go": true, "articles/routers.go": true, "users/routers.go": true,
		"common/database.go": true, "articles/models.go": true}
	paths := pickCodeFiles(&Stack{Runtime: "go", Entrypoint: "."}, files)
	if !containsStr(paths, "hello.go") || !containsStr(paths, "articles/routers.go") {
		t.Fatalf("paths = %v", paths)
	}
}

func TestExtractRoutes(t *testing.T) {
	cf := &CodeFacts{}
	seen := map[string]bool{}
	extractFacts(cf, "go", "hello.go", "r := gin.Default()\nv1 := r.Group(\"/api\")\nusers.UsersRegister(v1.Group(\"/users\"))\n"+
		"testAuth := r.Group(\"/api/ping\")\ntestAuth.GET(\"/\", func(c *gin.Context) {})\nr.GET(\"/articles/:slug\", x)\n", seen)
	extractFacts(cf, "go", "articles/routers.go", "router.GET(\"/feed\", ArticleFeed)\n// router.GET(\"/old\", x)\n", seen)
	extractFacts(cf, "python", "app/main/routes.py", "@bp.route('/explore')\n@bp.route('/user/<username>')\n"+
		"app.register_blueprint(auth_bp, url_prefix='/auth')\n@router.get(\"/items/{id}\")\n", seen)
	extractFacts(cf, "node", "src/app.js", "app.use('/api/users', userRoutes);\nrouter.get(`/health`, h);\n", seen)
	if strings.Join(cf.Routes, ",") != "/feed,/explore,/health" {
		t.Errorf("routes = %v", cf.Routes)
	}
	if strings.Join(cf.RoutePrefixes, ",") != "/api,/users,/api/ping,/auth,/api/users" {
		t.Errorf("prefixes = %v", cf.RoutePrefixes)
	}
}

func TestPythonForWheelPins(t *testing.T) {
	req := DepFile{Kind: "requirements.txt", Excerpt: "Flask==3.0.0\nmultidict==6.0.4\nMarkupSafe==2.1.3\n"}
	if v, why := pythonForOldPins([]DepFile{req}); v != "3.11" || why != "multidict==6.0.4" {
		t.Fatalf("v=%s why=%s", v, why)
	}
	req.Excerpt = "Flask==3.0.0\nmultidict==6.1.0\ngreenlet==3.0.1\n"
	if v, _ := pythonForOldPins([]DepFile{req}); v != "" {
		t.Fatalf("pin baru tidak perlu Python lama: %s", v)
	}
	// Pin di bawah batas potongan 3000 byte tetap terbaca dari isi lengkap.
	long := DepFile{Path: "requirements.txt", Kind: "requirements.txt"}
	parseDep(&long, strings.Repeat("some-package-name==1.2.3\n", 150)+"multidict==6.0.4\n")
	long.Excerpt = "dipotong"
	if v, _ := pythonForOldPins([]DepFile{long}); v != "3.11" {
		t.Fatalf("pin di akhir file terlewat: %q", v)
	}
	// Pin yang butuh 3.8 tidak boleh "dinaikkan" ke 3.11.
	req.Excerpt = "Flask==1.0.2\nnumpy==1.21.0\n"
	if v, _ := pythonForOldPins([]DepFile{req}); v != "3.8" {
		t.Fatalf("v=%s", v)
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
