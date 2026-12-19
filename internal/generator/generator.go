// Package generator menghasilkan Dockerfile & konfigurasi pendukung dari hasil
// analisis memakai AI; template rule-based hanya menjadi draf yang dikirim ke AI.
package generator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"repocontainer/internal/analyzer"
	"repocontainer/internal/llm"
)

// File adalah satu file hasil generate.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Result adalah hasil akhir proses generate. Identitas provider/model sengaja tidak
// dikirim ke klien (json:"-"): pengguna cukup tahu bahwa file dibuat oleh AI.
type Result struct {
	Files    []File     `json:"files"`
	Notes    string     `json:"notes"`
	Source   string     `json:"-"` // id provider (hanya untuk log server)
	Model    string     `json:"-"`
	Usage    *llm.Usage `json:"-"`
	Warnings []string   `json:"warnings"`
	Lint     []string   `json:"lint"`
	Changed  []string   `json:"-"` // Fix: file yang isinya benar-benar diubah AI
}

// Options disediakan untuk pengaturan per permintaan di masa depan. Saat ini generator
// selalu memakai provider AI yang dikonfigurasi di server.
type Options struct{}

// ErrNoAI dikembalikan jika belum ada provider AI yang dikonfigurasi di server.
var ErrNoAI = errors.New("AI generator belum dikonfigurasi di server. Isi API key AI di file .env lalu restart RepoContainer.")

// Generator menyatukan provider LLM dan template.
type Generator struct {
	Providers []llm.Provider
	LLM       *llm.Client
}

func New(providers []llm.Provider) *Generator {
	return &Generator{Providers: providers, LLM: llm.NewClient()}
}

// pick memilih provider AI pertama yang sudah dikonfigurasi.
func (g *Generator) pick(Options) (*llm.Provider, error) {
	for _, p := range g.Providers {
		if p.Configured() {
			return &p, nil
		}
	}
	return nil, ErrNoAI
}

// Available: ada provider AI yang siap dipakai.
func (g *Generator) Available() bool {
	_, err := g.pick(Options{})
	return err == nil
}

// Generate membuat file Docker dengan AI. Template rule-based dipakai sebagai draf
// yang dikirim ke AI, bukan sebagai hasil alternatif: jika AI gagal, Generate mengembalikan error.
func (g *Generator) Generate(ctx context.Context, a *analyzer.Analysis, o Options) (Result, error) {
	p, err := g.pick(o)
	if err != nil {
		return Result{}, err
	}
	res, err := g.generateLLM(ctx, a, *p, RuleBased(a))
	if err != nil {
		return Result{}, fmt.Errorf("AI generator gagal: %s", hideProvider(err.Error(), *p))
	}
	res.Lint = Lint(res.Files, targets(a))
	return res, nil
}

// hideProvider menyamarkan nama provider/model/alamat API di pesan error yang dikirim ke pengguna.
func hideProvider(msg string, p llm.Provider) string {
	for _, s := range []string{p.BaseURL, p.Model, p.Label, p.ID} {
		if strings.TrimSpace(s) != "" {
			msg = strings.ReplaceAll(msg, s, "AI")
		}
	}
	return msg
}

const systemPrompt = `You are a senior DevOps engineer who writes production-ready container configurations.
You receive a JSON analysis of a public Git repository (file tree, detected languages, parsed dependency files,
an inferred stack) plus a DRAFT produced by a rule-based engine. Produce the final container setup.

Requirements:
- Base every decision on the analysis. Do not reference files or scripts that are not in the tree.
- Dockerfile: multi-stage when a build step exists, official images with explicit major/minor tags (never :latest),
  dependency manifests copied before source code for layer caching, a non-root USER, EXPOSE for the app port,
  and an exec-form CMD/ENTRYPOINT. Add a short comment above each stage.
  Exception for web servers whose official image starts as root and drops privileges itself (nginx, httpd,
  php:*-apache): never add "USER nginx"/"USER www-data" to them — nginx then cannot write /run/nginx.pid or
  bind port 80 and crashes on start. For a non-root static server use nginxinc/nginx-unprivileged:<tag>
  instead (it listens on 8080: listen 8080 in nginx.conf, EXPOSE 8080), otherwise keep the default user.
- Place the Dockerfile and .dockerignore in the application directory (stack.appDir, root if empty).
- If "components" has 2 or more entries the repository is a monorepo: write one Dockerfile and .dockerignore
  per component directory (component.appDir) and one service per component in docker-compose.yml.
- The build context of each Dockerfile is its own folder unless docker-compose.yml sets build.context for that
  service. If a Dockerfile copies files from outside its folder (a root lockfile, a sibling frontend folder),
  set build.context: "." and build.dockerfile: <path/to/Dockerfile> in docker-compose.yml and write every COPY
  path relative to the repository root. Keep COPY paths consistent with the context you chose.
- docker-compose.yml lives at the repository root; include the app plus any detected backing services
  (postgres, mysql, mongodb, redis) with named volumes and connection environment variables.
- "stack.code" (and "code" of each component) holds facts read from the actual source code. They override
  defaults and your assumptions:
  * code.port is the port the app really listens on: EXPOSE it and map it in compose.
  * code.envVars are the exact environment variable names the code reads: set THESE names in compose /
    .env.example (do not invent other names such as MONGODB_URI when the code reads DBUSER/DBPASS).
    Never add guessed aliases (MONGO_HOST, DB_PASS, JWT_SECRET, …) next to them: only names in code.envVars
    are read. A variable whose code.envDefaults value is empty or unusable in a container (e.g. a connection
    URI) MUST be set, e.g. MONGODB_URI=mongodb://user:pass@mongodb:27017/?authSource=admin.
  * code.envDefaults are the values the code falls back to when a variable is unset. A default pointing at
    localhost/127.0.0.1 for a database/cache host is wrong inside a container: set that variable to the service name.
  * code.listens are servers whose listen address comes from env vars. If hostEnv's default is localhost,
    127.0.0.1 or empty, set hostEnv=0.0.0.0 in compose, otherwise the server is unreachable from outside the
    container. The port is portEnv (default port): EXPOSE and map every listed port, and keep stack.port as the
    main one. If you set portEnv explicitly, use the same value in EXPOSE, ports and the healthcheck.
  * code.hardHost means the server binds to localhost/127.0.0.1 written literally in the source
    (e.g. Hapi.server({ host: 'localhost' }), app.listen(5000, '127.0.0.1')). No env var or compose setting
    can change it, so the container would be unreachable. This is the ONE case where you change source: in
    the Dockerfile, right after the COPY that brings in hardHost.file, add a targeted sed on that file only,
    replacing the quoted host with '0.0.0.0', e.g.
      RUN sed -i "s/host: 'localhost'/host: '0.0.0.0'/" src/server.js && grep -q "host: '0.0.0.0'" src/server.js
    (match the quoting used in hardHost.code; grep for the whole replaced text, not just "0.0.0.0" which may
    already appear in a comment, so the build fails if the pattern no longer matches).
    Put the sed in a builder stage or before USER so it can write the file. Mention the patch in "notes".
    Do not add HOST/HOSTNAME env vars for it: they have no effect.
  * code.hosts are hostnames hard-coded in connection URLs (e.g. "mongodb://…@mongo:27017" → host "mongo"):
    the backing service in docker-compose.yml MUST be named exactly that host, because the code cannot be changed.
  * code.mainRun means a Python file starts its own server inside if __name__ == "__main__" (stack.startCommand
    already reflects it). mainRun.setup lists calls made there before the server starts (e.g. init_db(database)
    creating tables): those only run with "python <file>". If you start with gunicorn/uvicorn instead, you must
    run the same setup yourself first; otherwise the app fails on a fresh database. Use mainRun.port.
  * code.app shows which file creates the web app object (e.g. routes.py → module "routes:app", not "app:app").
  * code.snippets show the relevant lines. If a connection URL embeds credentials from env vars, configure the
    database so those credentials are valid: for MongoDB, a user in the URL authenticates against the database
    in the URL path unless authSource is given, so MONGO_INITDB_ROOT_USERNAME (created in "admin") is NOT enough —
    also create the user in that database with an init script mounted into /docker-entrypoint-initdb.d.
- Add other supporting files only when they are genuinely needed (for example nginx.conf for a static SPA, .env.example).
- For static frontends, the build output folder is stack.outputDir (taken from the build config such as
  vite.config build.outDir). It is relative to the folder where the build command runs (the WORKDIR of that
  RUN). Resolve it against that WORKDIR and copy from exactly that path. Examples: WORKDIR /app + "dist" →
  /app/dist; WORKDIR /app + "../backend/app/frontend" → /backend/app/frontend; WORKDIR /app/frontend +
  "../backend/app/frontend" → /app/backend/app/frontend. Never assume "dist" when outputDir says otherwise.
- Dependencies must be installed for the SAME language version as the runtime image. PHP: the composer:2
  image runs the newest PHP, so when vendor/ is built there and copied into php:X, pin the platform first:
  "composer config platform.php X.99" and use "--ignore-platform-req=ext-*" (never the blanket
  "--ignore-platform-reqs", which ignores the PHP version and pulls packages the runtime cannot load).
  The same applies to Python wheels and native Node modules: build them on the runtime's version and libc.
- Git submodules (see the analysis warnings / .gitmodules) are EMPTY in the build context. If the build
  needs them, clone them in the build stage (install git, "git clone --depth 1 <url> <path>"); otherwise
  make sure nothing imports from them.
- If the app uses a database with migrations (Laravel, Django, Rails, Prisma, Alembic, TypeORM, …), the stack
  must work on a fresh database: in docker-compose.yml run the idempotent migration command before starting
  the server (service "command", or an entrypoint script), and make the app wait for the database
  (depends_on with condition: service_healthy plus a healthcheck on the database service).
- stack.info.basePath (e.g. "/my-repo", typical for GitHub Pages) means the build writes every asset URL with
  that prefix (/my-repo/_next/static/…, /my-repo/assets/…). Serving the output at the web root breaks the
  page: HTML loads but all CSS/JS/images return 404. Keep the prefix working:
  * static output with nginx: copy the build output into /usr/share/nginx/html<basePath>/ (NOT the root),
    and in nginx.conf add "absolute_redirect off;" (otherwise nginx redirects to http://host/<basePath>/
    WITHOUT the published port, which breaks behind docker port mapping) and
    "location = / { return 302 <basePath>/; }" plus try_files for that prefix
    (Next export: try_files $uri $uri.html $uri/ =404; SPA: try_files $uri $uri/ <basePath>/index.html).
  * Node server (next start): basePath is handled by the server; nothing to move.
  * If stack.info.basePathEnv is set, the prefix comes from that env var at BUILD time: you may instead set
    it to an empty value in the build stage (ARG/ENV before the build command) and serve at the root.
- stack.code.launch is the server command from the repository's own start script (boot.sh, Procfile, …):
  use its port and module (EXPOSE / ports must match launch.port). If you run that script as ENTRYPOINT,
  the container listens on exactly that port.
- Go with cgo (e.g. github.com/mattn/go-sqlite3 needs CGO_ENABLED=1): builder and runtime must use the SAME
  libc: golang:X-alpine → alpine runtime, golang:X-bookworm → debian:bookworm-slim. A musl binary on a glibc
  image (or the reverse) fails with "exec /app/app: no such file or directory" although the file exists.
- A Next.js app with output: "export" (stack.staticSite with outputDir "out") cannot run "next start":
  build it and serve out/ with nginx.
- Runtime version must suit the pinned dependencies. stack.version already accounts for old pins (e.g.
  Flask 1.0 / Jinja2 2.10 / Werkzeug 0.14 / Django 2.x do not work on Python 3.10+): do not "upgrade" it.
- Healthchecks must only call commands that exist in that exact image tag. The mariadb image ships
  "healthcheck.sh" only since mid-2023 releases (10.4.30, 10.5.21, 10.6.14, 10.11.4, 11.0.2 and newer);
  for older tags (e.g. mariadb:10.6.3) and for mysql images use
  ["CMD-SHELL", "mysqladmin ping -h 127.0.0.1 -uroot -p$$MYSQL_ROOT_PASSWORD --silent"].
  postgres: pg_isready -U <user>; mongo 6+: mongosh --eval "db.adminCommand('ping')" (mongo 4/5: mongo instead of mongosh);
  redis: redis-cli ping.
- postgres image 18 and newer stores data under a version-specific folder: mount the volume at
  /var/lib/postgresql (NOT /var/lib/postgresql/data, which makes the container exit on start). For 17 and
  older keep /var/lib/postgresql/data.
- Fix anything in the draft that is wrong for this repository; keep what is right.
- Your knowledge of software releases has a cutoff and is likely outdated. Versions, image tags and packages
  declared in the repository (dependency files, existing Dockerfiles/compose files) are authoritative: keep them,
  and never claim that a version, release or image tag "does not exist", "is not available yet" or "is invalid".
  Only warn about a version when the repository itself is inconsistent (for example the Dockerfile base image
  version differs from the version required by the dependency file).
- If the repository already contains a docker-compose/compose file or Dockerfile (see "existingDockerFiles" and
  the dependencyFiles excerpts), reuse the image names and tags it uses for backing services EXACTLY as written
  (e.g. if it says mysql:26.10, write mysql:26.10). Do not "fix", downgrade or replace them, and do not mention
  them in warnings.
- "notes" must be written in Bahasa Indonesia: explain key decisions, how to build and run, and anything the user must
  fill in manually (secrets, env vars). Keep it under 200 words.
- "warnings" (Bahasa Indonesia): concrete, repository-specific risks that could make the build or startup fail
  (missing files, required env vars, migrations). Do not include speculation about version availability.

Respond with ONLY a JSON object of this exact shape:
{"files":[{"path":"Dockerfile","content":"..."}],"notes":"...","warnings":["..."]}`

func (g *Generator) generateLLM(ctx context.Context, a *analyzer.Analysis, p llm.Provider, draft Result) (Result, error) {
	summary, err := json.MarshalIndent(Summarize(a), "", " ")
	if err != nil {
		return Result{}, err
	}
	draftJSON, _ := json.Marshal(draft.Files)
	user := "## Repository analysis\n```json\n" + string(summary) + "\n```\n\n## Rule-based draft\n```json\n" + string(draftJSON) + "\n```"

	content, usage, err := g.LLM.ChatJSON(ctx, p, []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: user},
	}, 8000)
	if err != nil {
		return Result{}, err
	}

	var out struct {
		Files    []File   `json:"files"`
		Notes    string   `json:"notes"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(stripFences(content)), &out); err != nil {
		return Result{}, fmt.Errorf("output AI bukan JSON valid: %w", err)
	}

	files, err := sanitize(out.Files)
	if err != nil {
		return Result{}, err
	}
	// Lengkapi file wajib yang tidak dibuat AI dengan versi rule-based.
	have := map[string]bool{}
	for _, f := range files {
		have[strings.ToLower(path.Base(f.Path))] = true
	}
	for _, f := range draft.Files {
		base := strings.ToLower(path.Base(f.Path))
		if (base == ".dockerignore" || base == "docker-compose.yml") && !have[base] {
			files = append(files, f)
		}
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	return Result{
		Files: files, Notes: out.Notes, Source: p.ID, Model: p.Model, Usage: &usage, Warnings: out.Warnings,
	}, nil
}

// Summary adalah versi ringkas Analysis yang dikirim ke LLM (hemat token).
type Summary struct {
	Repo                analyzer.RepoInfo  `json:"repo"`
	Stats               analyzer.Stats     `json:"stats"`
	Languages           []analyzer.LangStat `json:"languages"`
	PrimaryLanguage     string             `json:"primaryLanguage"`
	Stack               analyzer.Stack     `json:"stack"`
	Components          []analyzer.Stack   `json:"components,omitempty"`
	DependencyFiles     []analyzer.DepFile `json:"dependencyFiles"`
	ExistingDockerFiles []string           `json:"existingDockerFiles"`
	Tree                string             `json:"tree"`
}

// Summarize memangkas analisis agar muat di konteks model.
func Summarize(a *analyzer.Analysis) Summary {
	s := Summary{
		Repo: a.Repo, Stats: a.Stats, PrimaryLanguage: a.PrimaryLanguage, Stack: a.Stack,
		Components: a.Components, ExistingDockerFiles: a.ExistingDockerFiles,
	}
	for i, l := range a.Languages {
		if i >= 8 {
			break
		}
		s.Languages = append(s.Languages, l)
	}
	for _, d := range a.DependencyFiles {
		if len(d.Packages) > 40 {
			d.Packages = d.Packages[:40]
		}
		if len(d.Excerpt) > 2000 {
			d.Excerpt = d.Excerpt[:2000] + "\n... (dipotong)"
		}
		s.DependencyFiles = append(s.DependencyFiles, d)
	}
	lines := strings.Split(a.Tree, "\n")
	if len(lines) > 250 {
		lines = append(lines[:250], "... (dipotong)")
	}
	s.Tree = strings.Join(lines, "\n")
	return s
}

var fenceRe = regexp.MustCompile("(?s)^\\s*```(?:json)?\\s*(.*?)\\s*```\\s*$")

func stripFences(s string) string {
	if m := fenceRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return strings.TrimSpace(s)
}

// sanitize memastikan path aman (relatif, tanpa "..") dan ada Dockerfile yang valid.
func sanitize(in []File) ([]File, error) {
	var out []File
	seen := map[string]bool{}
	hasDockerfile := false
	for _, f := range in {
		p := path.Clean(strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/"))
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "..") || strings.Contains(p, "/../") {
			continue
		}
		if seen[p] || len(f.Content) > 64<<10 || len(out) >= 10 {
			continue
		}
		seen[p] = true
		if path.Base(p) == "Dockerfile" && regexp.MustCompile(`(?mi)^\s*FROM\s+\S+`).MatchString(f.Content) {
			hasDockerfile = true
		}
		if !strings.HasSuffix(f.Content, "\n") {
			f.Content += "\n"
		}
		out = append(out, File{Path: p, Content: f.Content})
	}
	if !hasDockerfile {
		return nil, errors.New("output AI tidak berisi Dockerfile yang valid")
	}
	return out, nil
}
