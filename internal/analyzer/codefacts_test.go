package analyzer

import (
	"strings"
	"testing"
)

func TestExtractFactsNode(t *testing.T) {
	src := "const express = require('express');\n" +
		"const PORT = 10001;\n" +
		"// mongoose.connect('mongodb://localhost/old')\n" +
		"mongoose.connect(`mongodb://${process.env.DBUSER}:${process.env.DBPASS}@mongo:27017/mongection`, {useNewUrlParser: true})\n" +
		"const redis = createClient({ url: process.env['REDIS_URL'] || 'redis://cache:6379' });\n" +
		"server.listen(PORT);\n"
	cf := &CodeFacts{}
	extractFacts(cf, "node", "src/app.js", src, map[string]bool{})
	if cf.Port != 10001 {
		t.Errorf("port = %d", cf.Port)
	}
	if strings.Join(cf.EnvVars, ",") != "DBUSER,DBPASS,REDIS_URL" {
		t.Errorf("env = %v", cf.EnvVars)
	}
	if len(cf.Hosts) != 2 || cf.Hosts[0].Host != "mongo" || cf.Hosts[0].Scheme != "mongodb" || cf.Hosts[1].Host != "cache" {
		t.Errorf("hosts = %+v", cf.Hosts)
	}
	for _, s := range cf.Snippets {
		if strings.Contains(s, "localhost/old") {
			t.Errorf("baris komentar tidak boleh masuk: %s", s)
		}
	}
	if len(cf.Snippets) != 4 || !strings.HasPrefix(cf.Snippets[0], "src/app.js:2: ") {
		t.Errorf("snippets = %v", cf.Snippets)
	}
}

func TestExtractFactsOtherRuntimes(t *testing.T) {
	cf := &CodeFacts{}
	seen := map[string]bool{}
	extractFacts(cf, "python", "app/core/config.py", `DATABASE_URL = os.getenv("DATABASE_URL", "postgresql://app:pw@db:5432/app")`+"\nSECRET = os.environ['SECRET_KEY']\n", seen)
	extractFacts(cf, "go", "main.go", `dsn := os.Getenv("DSN")`+"\n", seen)
	extractFacts(cf, "java", "src/main/resources/application.yml", "url: ${DB_URL:jdbc:postgresql://localhost/x}\n", seen)
	if strings.Join(cf.EnvVars, ",") != "DATABASE_URL,SECRET_KEY,DSN,DB_URL" {
		t.Errorf("env = %v", cf.EnvVars)
	}
	if len(cf.Hosts) != 1 || cf.Hosts[0].Host != "db" {
		t.Errorf("hosts = %+v", cf.Hosts)
	}
	// ${PORT} di template string JS bukan pembacaan env.
	js := &CodeFacts{}
	extractFacts(js, "node", "a.js", "console.log(`listening on ${PORT}`)\n", map[string]bool{})
	if len(js.EnvVars) != 0 {
		t.Errorf("template literal JS terbaca sebagai env: %v", js.EnvVars)
	}
}

const gossipRoutes = `import os
from flask import Flask
from util.init_db import init_db

app = Flask(__name__)
app.config.from_pyfile('config.py')

@app.route('/', methods=['GET'])
def index():
    return 'ok'

if __name__ == '__main__':
    dbEndpoint = os.environ.get('MYSQL_ENDPOINT')
    database = DataBase(dbEndpoint, 'u', 'p', 'db')
    init_db(database)

    app.run(host='0.0.0.0', port=10007, debug=False)
`

func TestPythonMainRunFacts(t *testing.T) {
	cf := &CodeFacts{}
	extractFacts(cf, "python", "app/routes.py", gossipRoutes, map[string]bool{})
	if cf.App != "app/routes.py: app = Flask(__name__)" || cf.appVar != "app" {
		t.Fatalf("app = %q", cf.App)
	}
	mr := cf.MainRun
	if mr == nil || mr.File != "app/routes.py" || mr.Port != 10007 || mr.Host != "0.0.0.0" || strings.Join(mr.Setup, ",") != "init_db(database)" {
		t.Fatalf("mainRun = %+v", mr)
	}
	files := map[string]bool{"app/routes.py": true, "app/config.py": true, "app/requirements.txt": true}
	st := &Stack{Runtime: "python", AppDir: "app", Frameworks: []string{"Flask"}, Entrypoint: "app:app",
		StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000, ExtraPackages: []string{"gunicorn"}, Info: map[string]string{}}
	applyPythonEntry(st, cf, files)
	if st.StartCommand != "python routes.py" || st.Port != 10007 || st.Entrypoint != "routes.py" || len(st.ExtraPackages) != 0 {
		t.Fatalf("stack = %+v", st)
	}
}

func TestPythonAppModuleFix(t *testing.T) {
	// Tanpa setup di __main__ dan tanpa app.run: cukup betulkan path modul gunicorn.
	cf := &CodeFacts{}
	extractFacts(cf, "python", "web/server.py", "from flask import Flask\napp = Flask(__name__)\n", map[string]bool{})
	st := &Stack{Runtime: "python", Entrypoint: "app:app", StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000, Info: map[string]string{}}
	applyPythonEntry(st, cf, map[string]bool{"web/server.py": true})
	if st.StartCommand != "gunicorn --bind 0.0.0.0:8000 web.server:app" {
		t.Fatalf("start = %q", st.StartCommand)
	}
	// app.run() tanpa host: tidak boleh dipakai sebagai perintah start (hanya localhost container).
	cf2 := &CodeFacts{}
	extractFacts(cf2, "python", "app.py", "from flask import Flask\napp = Flask(__name__)\nif __name__ == '__main__':\n    db.create_all()\n    app.run(debug=True)\n", map[string]bool{})
	st2 := &Stack{Runtime: "python", Frameworks: []string{"Flask"}, Entrypoint: "app:app", StartCommand: "gunicorn --bind 0.0.0.0:8000 app:app", Port: 8000, Info: map[string]string{}}
	applyPythonEntry(st2, cf2, map[string]bool{"app.py": true})
	if st2.StartCommand != "gunicorn --bind 0.0.0.0:8000 app:app" || cf2.MainRun == nil || cf2.MainRun.Setup[0] != "db.create_all()" {
		t.Fatalf("start = %q mainRun = %+v", st2.StartCommand, cf2.MainRun)
	}
}

func TestPythonForOldPins(t *testing.T) {
	g := []DepFile{{Kind: "requirements.txt", Excerpt: "Click==7.0\nFlask==1.0.2\nJinja2==2.10\nWerkzeug==0.14.1\n"}}
	if v, why := pythonForOldPins(g); v != "3.8" || why == "" {
		t.Fatalf("v=%q why=%q", v, why)
	}
	if v, _ := pythonForOldPins([]DepFile{{Kind: "requirements.txt", Excerpt: "Django==1.11.29\n"}}); v != "3.7" {
		t.Fatalf("django lama = %q", v)
	}
	if v, _ := pythonForOldPins([]DepFile{{Kind: "requirements.txt", Excerpt: "Flask==3.0.0\nJinja2>=3\n"}}); v != "" {
		t.Fatalf("pin baru tidak boleh mengubah versi: %q", v)
	}
}

func TestURLHost(t *testing.T) {
	for in, want := range map[string]string{
		"${U}:${P}@mongo:27017/db": "mongo",
		"user:p@ss@db/app":         "db",
		"redis:6379":               "redis",
		"${HOST}:5432/app":         "",
		"{host}/x":                 "",
		"localhost":                "localhost",
	} {
		if got := urlHost(in); got != want {
			t.Errorf("urlHost(%q) = %q, mau %q", in, got, want)
		}
	}
}

func TestNodeEntryAndCodeFiles(t *testing.T) {
	files := map[string]bool{"package.json": true, "src/app.js": true, "src/db.js": true, "src/models/user.js": true,
		"src/public/view/index.js": true, "test/app.test.js": true, "Makefile": true}
	has := func(p string) bool { return files[p] }
	if got := nodeEntry("app.js", has); got != "src/app.js" {
		t.Fatalf("nodeEntry = %q", got)
	}
	if got := nodeEntry("src/app.js", has); got != "src/app.js" {
		t.Fatalf("nodeEntry tepat = %q", got)
	}
	st := &Stack{Runtime: "node", Entrypoint: "src/app.js", Info: map[string]string{}}
	got := strings.Join(pickCodeFiles(st, files), ",")
	if got != "src/app.js,src/db.js" {
		t.Fatalf("pickCodeFiles = %s", got)
	}
}
