package generator

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"repocontainer/internal/analyzer"
)

// RuleBased menghasilkan Dockerfile, .dockerignore, dan docker-compose.yml
// dari template bawaan tanpa AI. Dipakai sebagai fallback sekaligus draf untuk LLM.
func RuleBased(a *analyzer.Analysis) Result {
	stacks := targets(a)
	var files []File
	notes := ""
	for _, st := range stacks {
		f, n := componentFiles(a, st)
		files = append(files, f...)
		notes += n
	}
	files = append(files, File{Path: "docker-compose.yml", Content: compose(a, stacks)})

	notes += "Cara menjalankan (dari root repositori):\n  docker compose up --build\n"
	if len(stacks) == 1 {
		st := stacks[0]
		ctxDir := "."
		if st.AppDir != "" {
			ctxDir = st.AppDir
		}
		notes += fmt.Sprintf("atau tanpa compose:\n  docker build -t %s %s\n  docker run --rm -p %d:%d %s\n",
			imageName(a), ctxDir, hostPort(st), containerPort(st), imageName(a))
	}
	for i, st := range stacks {
		if p := assignedPorts(stacks)[i]; p > 0 {
			notes += fmt.Sprintf("%s dapat diakses di http://localhost:%d\n", serviceName(st, len(stacks)), p)
		}
	}
	return Result{Files: files, Notes: notes, Source: "rule-based", Warnings: []string{}}
}

// targets mengembalikan komponen yang perlu dibuatkan container.
func targets(a *analyzer.Analysis) []analyzer.Stack {
	if len(a.Components) >= 2 {
		return a.Components
	}
	return []analyzer.Stack{a.Stack}
}

// componentFiles membuat Dockerfile (+ file pendukung) untuk satu komponen.
func componentFiles(a *analyzer.Analysis, st analyzer.Stack) ([]File, string) {
	var df, notes string
	var extra []File

	switch st.Runtime {
	case "node":
		if st.StaticSite {
			df = nodeStatic(st)
			extra = append(extra, File{Path: join(st.AppDir, "nginx.conf"), Content: nginxSPA})
		} else {
			df = nodeServer(st)
		}
		if s := st.Info["prismaSchema"]; s != "" {
			notes += "Prisma: setelah container jalan, terapkan migrasi database dengan\n  docker compose exec " + st.Name + " npx prisma migrate deploy --schema=" + s + "\n"
		}
	case "python":
		df = python(st)
		if contains(st.Frameworks, "Django") {
			notes += "Django: jalankan migrasi dengan `docker compose exec " + st.Name + " python manage.py migrate`.\n"
		}
	case "go":
		df = golang(st)
	case "java":
		df = java(st)
	case "php":
		df = php(st)
		if contains(st.Frameworks, "Laravel") {
			notes += "Laravel membutuhkan APP_KEY: jalankan `php artisan key:generate --show` lalu isi di environment.\n"
		}
	case "ruby":
		df = ruby(st)
		if contains(st.Frameworks, "Rails") {
			notes += "Rails membutuhkan SECRET_KEY_BASE / RAILS_MASTER_KEY saat runtime.\n"
		}
	case "rust":
		df = rust(st)
	case "dotnet":
		df = dotnet(st)
	case "static":
		df = staticSite(st)
	default:
		df = unknown(a)
		notes += "Stack tidak dikenali; Dockerfile berisi kerangka yang harus dilengkapi manual.\n"
	}

	files := []File{
		{Path: join(st.AppDir, "Dockerfile"), Content: df},
		{Path: join(st.AppDir, ".dockerignore"), Content: dockerignore(st)},
	}
	return append(files, extra...), notes
}

// ---------- template per runtime ----------

func nodeInstall(st analyzer.Stack, prodOnly bool) (copyLine, install string) {
	switch st.PackageManager {
	case "pnpm":
		return "COPY package.json pnpm-lock.yaml ./", "RUN corepack enable && pnpm install --frozen-lockfile" + ifStr(prodOnly, " --prod")
	case "yarn":
		return "COPY package.json yarn.lock ./", "RUN corepack enable && yarn install" + ifStr(prodOnly, " --production")
	case "bun":
		return "COPY package.json bun.lock* bun.lockb* ./", "RUN npm install -g bun && bun install" + ifStr(prodOnly, " --production")
	default:
		if st.Info["lockfile"] == "true" {
			return "COPY package.json package-lock.json ./", "RUN npm ci" + ifStr(prodOnly, " --omit=dev")
		}
		return "COPY package.json ./", "RUN npm install" + ifStr(prodOnly, " --omit=dev")
	}
}

func nodeServer(st analyzer.Stack) string {
	img := "node:" + st.Version + "-alpine"
	var b strings.Builder
	header(&b, st)
	keepDev := st.Info["keepDevDeps"] == "true"
	prisma, osdeps := "", ""
	if s := st.Info["prismaSchema"]; s != "" {
		prisma = "RUN npx prisma generate --schema=" + s + "\n"
		osdeps = "# Prisma engine di Alpine membutuhkan OpenSSL\nRUN apk add --no-cache openssl\n"
	}
	if st.BuildCommand == "" {
		cp, inst := nodeInstall(st, !keepDev)
		fmt.Fprintf(&b, "FROM %s\n%sWORKDIR /app\nENV NODE_ENV=production\n\n%s\n%s\n\nCOPY --chown=node:node . .\n%s\n", img, osdeps, cp, inst, prisma)
	} else {
		cp, inst := nodeInstall(st, false)
		fmt.Fprintf(&b, "# ---- Tahap 1: install dependency & build ----\nFROM %s AS build\n%sWORKDIR /app\n%s\n%s\nCOPY . .\n%sRUN %s\n", img, osdeps, cp, inst, prisma, st.BuildCommand)
		if keepDev {
			b.WriteString("# devDependencies dipertahankan karena perintah start membutuhkannya\n")
		} else if st.PackageManager == "npm" {
			b.WriteString("RUN npm prune --omit=dev\n")
		}
		fmt.Fprintf(&b, "\n# ---- Tahap 2: image produksi ----\nFROM %s\n%sWORKDIR /app\nENV NODE_ENV=production\nCOPY --from=build --chown=node:node /app ./\n\n", img, osdeps)
	}
	fmt.Fprintf(&b, "ENV PORT=%d\nUSER node\nEXPOSE %d\n%s\n", st.Port, st.Port, cmd(st.StartCommand))
	return b.String()
}

func nodeStatic(st analyzer.Stack) string {
	cp, inst := nodeInstall(st, false)
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `# ---- Tahap 1: build aset statis ----
FROM node:%s-alpine AS build
WORKDIR /app
%s
%s
COPY . .
RUN %s

# ---- Tahap 2: sajikan dengan Nginx ----
FROM nginx:stable-alpine
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build %s /usr/share/nginx/html
EXPOSE 80
CMD ["nginx", "-g", "daemon off;"]
`, st.Version, cp, inst, st.BuildCommand, buildOutputPath(st.OutputDir))
	return b.String()
}

// buildOutputPath memetakan folder output build (relatif terhadap folder aplikasi) ke
// path absolut di stage build (WORKDIR /app). Output di luar folder aplikasi, mis.
// "../backend/app/frontend", menjadi "/backend/app/frontend".
func buildOutputPath(outDir string) string {
	if outDir == "" {
		outDir = "dist"
	}
	return path.Join("/app", outDir)
}

const nginxSPA = `server {
    listen 80;
    server_name _;
    root /usr/share/nginx/html;
    index index.html;

    # Fallback untuk Single Page Application (client-side routing)
    location / {
        try_files $uri $uri/ /index.html;
    }

    # Cache aset statis
    location ~* \.(js|css|png|jpg|jpeg|gif|svg|ico|woff2?)$ {
        expires 30d;
        add_header Cache-Control "public, immutable";
    }
}
`

func python(st analyzer.Stack) string {
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `FROM python:%s-slim
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1
WORKDIR /app

`, st.Version)
	extra := strings.Join(st.ExtraPackages, " ")
	switch {
	case st.Info["requirements"] != "":
		fmt.Fprintf(&b, "COPY %s ./requirements.txt\nRUN pip install -r requirements.txt%s\n\nCOPY . .\n", st.Info["requirements"], ifStr(extra != "", " "+extra))
	case st.PackageManager == "poetry":
		b.WriteString("RUN pip install poetry && poetry config virtualenvs.create false\nCOPY pyproject.toml poetry.lock* ./\nRUN poetry install --no-root --only main --no-interaction\n")
		if extra != "" {
			b.WriteString("RUN pip install " + extra + "\n")
		}
		b.WriteString("\nCOPY . .\n")
	case st.PackageManager == "uv":
		b.WriteString("COPY --from=ghcr.io/astral-sh/uv:latest /uv /bin/uv\nCOPY pyproject.toml uv.lock* ./\nRUN uv sync --no-dev --no-install-project\nENV PATH=\"/app/.venv/bin:$PATH\"\n")
		if extra != "" {
			b.WriteString("RUN uv pip install " + extra + "\n")
		}
		b.WriteString("\nCOPY . .\n")
	case st.PackageManager == "pipenv":
		b.WriteString("RUN pip install pipenv\nCOPY Pipfile Pipfile.lock* ./\nRUN pipenv install --system --deploy --ignore-pipfile || pipenv install --system\n")
		if extra != "" {
			b.WriteString("RUN pip install " + extra + "\n")
		}
		b.WriteString("\nCOPY . .\n")
	default:
		fmt.Fprintf(&b, "COPY . .\nRUN pip install .%s\n", ifStr(extra != "", " "+extra))
	}
	if contains(st.Frameworks, "Django") {
		b.WriteString("\n# Kumpulkan file statis Django (abaikan jika belum dikonfigurasi)\nRUN python manage.py collectstatic --noinput || true\n")
	}
	b.WriteString("\nRUN useradd --create-home --uid 10001 appuser\nUSER appuser\n")
	if st.Port > 0 {
		fmt.Fprintf(&b, "EXPOSE %d\n", st.Port)
	}
	b.WriteString(cmd(st.StartCommand) + "\n")
	return b.String()
}

func golang(st analyzer.Stack) string {
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `# ---- Tahap 1: compile ----
FROM golang:%s-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/app %s

# ---- Tahap 2: image minimal ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
EXPOSE %d
USER nonroot:nonroot
ENTRYPOINT ["/app"]
`, st.Version, st.Entrypoint, st.Port)
	return b.String()
}

func java(st analyzer.Stack) string {
	var b strings.Builder
	header(&b, st)
	wrapper := st.Info["wrapper"] == "true"
	if st.BuildTool == "maven" {
		if wrapper {
			fmt.Fprintf(&b, "FROM eclipse-temurin:%s-jdk AS build\nWORKDIR /app\nCOPY mvnw pom.xml ./\nCOPY .mvn .mvn\nRUN chmod +x mvnw && ./mvnw -B dependency:go-offline\nCOPY src ./src\nRUN ./mvnw -B package -DskipTests\n", st.Version)
		} else {
			fmt.Fprintf(&b, "FROM maven:3.9-eclipse-temurin-%s AS build\nWORKDIR /app\nCOPY pom.xml .\nRUN mvn -B dependency:go-offline\nCOPY src ./src\nRUN mvn -B package -DskipTests\n", st.Version)
		}
		b.WriteString("RUN find target -maxdepth 1 -name \"*.jar\" ! -name \"*-sources.jar\" ! -name \"*-javadoc.jar\" -exec cp {} /app/app.jar \\;\n")
	} else {
		if wrapper {
			fmt.Fprintf(&b, "FROM eclipse-temurin:%s-jdk AS build\nWORKDIR /app\nCOPY . .\nRUN chmod +x gradlew && ./gradlew build -x test --no-daemon\n", st.Version)
		} else {
			fmt.Fprintf(&b, "FROM gradle:8-jdk%s AS build\nWORKDIR /app\nCOPY . .\nRUN gradle build -x test --no-daemon\n", st.Version)
		}
		b.WriteString("RUN find build/libs -name \"*.jar\" ! -name \"*-plain.jar\" -exec cp {} /app/app.jar \\;\n")
	}
	fmt.Fprintf(&b, `
# ---- Tahap 2: runtime JRE ----
FROM eclipse-temurin:%s-jre
WORKDIR /app
RUN useradd --system --create-home appuser
COPY --from=build /app/app.jar app.jar
USER appuser
EXPOSE %d
ENTRYPOINT ["java", "-XX:MaxRAMPercentage=75", "-jar", "app.jar"]
`, st.Version, st.Port)
	return b.String()
}

func php(st analyzer.Stack) string {
	laravel := contains(st.Frameworks, "Laravel")
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `# ---- Tahap 1: dependency Composer ----
FROM composer:2 AS vendor
WORKDIR /app
COPY composer.json composer.lock* ./
# Image composer memakai PHP terbaru; kunci platform ke versi PHP runtime agar dependency
# yang dipilih cocok dengan image tahap 2 (ekstensi PHP dipasang di tahap 2).
RUN composer config platform.php %s.99 \
    && composer install --no-dev --no-scripts --no-autoloader --prefer-dist --ignore-platform-req=ext-*
COPY . .
RUN composer dump-autoload --optimize --no-dev

# ---- Tahap 2: PHP + Apache ----
FROM php:%s-apache
RUN apt-get update && apt-get install -y --no-install-recommends libzip-dev libpq-dev \
    && docker-php-ext-install pdo pdo_mysql pdo_pgsql zip \
    && a2enmod rewrite \
    && rm -rf /var/lib/apt/lists/*
`, st.Version, st.Version)
	if laravel {
		b.WriteString(`ENV APACHE_DOCUMENT_ROOT=/var/www/html/public
RUN sed -ri -e 's!/var/www/html!${APACHE_DOCUMENT_ROOT}!g' /etc/apache2/sites-available/*.conf \
    && sed -ri -e 's!/var/www/!${APACHE_DOCUMENT_ROOT}!g' /etc/apache2/apache2.conf /etc/apache2/conf-available/*.conf
COPY --from=vendor /app /var/www/html
RUN chown -R www-data:www-data /var/www/html/storage /var/www/html/bootstrap/cache
`)
	} else {
		b.WriteString("COPY --from=vendor /app /var/www/html\nRUN chown -R www-data:www-data /var/www/html\n")
	}
	b.WriteString("EXPOSE 80\n")
	return b.String()
}

func ruby(st analyzer.Stack) string {
	var b strings.Builder
	header(&b, st)
	rails := contains(st.Frameworks, "Rails")
	fmt.Fprintf(&b, `FROM ruby:%s-slim
RUN apt-get update && apt-get install -y --no-install-recommends build-essential libpq-dev libyaml-dev git \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
ENV BUNDLE_WITHOUT="development:test"%s
COPY Gemfile Gemfile.lock* ./
RUN bundle install
COPY . .
`, st.Version, ifStr(rails, " \\\n    RAILS_ENV=production RAILS_LOG_TO_STDOUT=1 RAILS_SERVE_STATIC_FILES=1"))
	if rails {
		b.WriteString("RUN SECRET_KEY_BASE_DUMMY=1 bundle exec rails assets:precompile || true\n")
	}
	start := st.StartCommand
	if start == "" {
		start = "bundle exec ruby app.rb"
	}
	fmt.Fprintf(&b, "RUN useradd --create-home appuser && chown -R appuser /app\nUSER appuser\nEXPOSE %d\n%s\n", st.Port, cmd(start))
	return b.String()
}

func rust(st analyzer.Stack) string {
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `# ---- Tahap 1: compile ----
FROM rust:1-slim-bookworm AS build
WORKDIR /app
RUN apt-get update && apt-get install -y --no-install-recommends pkg-config libssl-dev && rm -rf /var/lib/apt/lists/*
COPY . .
RUN cargo build --release

# ---- Tahap 2: runtime ----
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libssl3 && rm -rf /var/lib/apt/lists/* \
    && useradd --system appuser
COPY --from=build /app/target/release/%s /usr/local/bin/app
USER appuser
EXPOSE %d
CMD ["app"]
`, st.Entrypoint, st.Port)
	return b.String()
}

func dotnet(st analyzer.Stack) string {
	proj := st.Entrypoint
	dll := strings.TrimSuffix(strings.TrimSuffix(proj, ".csproj"), ".fsproj") + ".dll"
	runtimeImg := "runtime"
	if contains(st.Frameworks, "ASP.NET Core") {
		runtimeImg = "aspnet"
	}
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, `# ---- Tahap 1: publish ----
FROM mcr.microsoft.com/dotnet/sdk:%[1]s AS build
WORKDIR /src
COPY . .
RUN dotnet restore "%[2]s"
RUN dotnet publish "%[2]s" -c Release -o /app/publish /p:UseAppHost=false

# ---- Tahap 2: runtime ----
FROM mcr.microsoft.com/dotnet/%[3]s:%[1]s
WORKDIR /app
COPY --from=build /app/publish .
ENV ASPNETCORE_HTTP_PORTS=%[4]d
EXPOSE %[4]d
USER $APP_UID
ENTRYPOINT ["dotnet", "%[5]s"]
`, st.Version, proj, runtimeImg, st.Port, dll)
	return b.String()
}

func staticSite(st analyzer.Stack) string {
	src := "."
	if st.OutputDir != "" {
		src = st.OutputDir
	}
	var b strings.Builder
	header(&b, st)
	fmt.Fprintf(&b, "FROM nginx:stable-alpine\nCOPY %s /usr/share/nginx/html\nEXPOSE 80\nCMD [\"nginx\", \"-g\", \"daemon off;\"]\n", src)
	return b.String()
}

func unknown(a *analyzer.Analysis) string {
	return fmt.Sprintf(`# Dockerfile kerangka — stack untuk %s tidak dapat dikenali otomatis.
# Bahasa utama terdeteksi: %s
# TODO: ganti base image, langkah install dependency, dan perintah start.
FROM debian:bookworm-slim
WORKDIR /app
COPY . .
CMD ["sh", "-c", "echo 'Lengkapi perintah start di Dockerfile' && sleep infinity"]
`, a.Repo.FullName, defaultStr(a.PrimaryLanguage, "-"))
}

// ---------- .dockerignore ----------

func dockerignore(st analyzer.Stack) string {
	lines := []string{".git", ".gitignore", ".github", ".gitlab-ci.yml", ".vscode", ".idea", "*.log", ".DS_Store",
		"Dockerfile*", "docker-compose*.yml", "compose*.yaml", ".dockerignore", ".env", ".env.*", "!.env.example", "README*", "coverage"}
	switch st.Runtime {
	case "node":
		lines = append(lines, "node_modules", "npm-debug.log*", ".next", ".nuxt", ".output", "dist", "build")
	case "python":
		lines = append(lines, "__pycache__", "*.pyc", ".venv", "venv", "env", ".pytest_cache", ".mypy_cache", "*.egg-info")
	case "go":
		lines = append(lines, "bin", "*.exe", "*.test", "vendor")
	case "java":
		lines = append(lines, "target", "build", ".gradle", "out")
	case "php":
		lines = append(lines, "vendor", "node_modules", "storage/logs/*", "storage/framework/cache/*")
	case "ruby":
		lines = append(lines, "log/*", "tmp/*", "vendor/bundle", "node_modules")
	case "rust":
		lines = append(lines, "target")
	case "dotnet":
		lines = append(lines, "bin", "obj", "*.user")
	}
	return strings.Join(lines, "\n") + "\n"
}

// ---------- docker-compose.yml ----------

// serviceName memberi nama service compose untuk sebuah komponen.
func serviceName(st analyzer.Stack, total int) string {
	if total <= 1 {
		return "app"
	}
	var b strings.Builder
	for _, r := range strings.ToLower(st.Name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "app"
	}
	return b.String()
}

// assignedPorts memberi port host unik untuk tiap komponen (0 = tidak dipublikasikan).
func assignedPorts(stacks []analyzer.Stack) []int {
	used := map[int]bool{}
	out := make([]int, len(stacks))
	for i, st := range stacks {
		p := hostPort(st)
		if p <= 0 {
			continue
		}
		for used[p] {
			p++
		}
		used[p] = true
		out[i] = p
	}
	return out
}

func compose(a *analyzer.Analysis, stacks []analyzer.Stack) string {
	var b strings.Builder
	b.WriteString("services:\n")

	svcSet := map[string]bool{}
	for _, st := range stacks {
		for _, s := range st.Services {
			svcSet[s] = true
		}
	}
	svcs := make([]string, 0, len(svcSet))
	for s := range svcSet {
		svcs = append(svcs, s)
	}
	sort.Strings(svcs)

	ports := assignedPorts(stacks)
	for i, st := range stacks {
		writeAppService(&b, st, serviceName(st, len(stacks)), ports[i])
		b.WriteString("\n")
	}
	writeBackingServices(&b, svcs)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func writeAppService(b *strings.Builder, st analyzer.Stack, name string, hostP int) {
	ctxDir := "."
	if st.AppDir != "" {
		ctxDir = "./" + st.AppDir
	}
	fmt.Fprintf(b, "  %s:\n", name)
	fmt.Fprintf(b, "    build:\n      context: %s\n      dockerfile: Dockerfile\n", ctxDir)
	if hostP > 0 {
		fmt.Fprintf(b, "    ports:\n      - \"%d:%d\"\n", hostP, containerPort(st))
	}
	env := map[string]string{}
	svcs := append([]string{}, st.Services...)
	sort.Strings(svcs)
	for _, s := range svcs {
		switch s {
		case "postgres":
			env["DATABASE_URL"] = "postgres://app:app@postgres:5432/app"
		case "mysql":
			key := "DATABASE_URL"
			if _, taken := env[key]; taken {
				key = "MYSQL_URL"
			}
			env[key] = "mysql://app:app@mysql:3306/app"
		case "mongodb":
			env["MONGODB_URI"] = "mongodb://mongodb:27017/app"
		case "redis":
			env["REDIS_URL"] = "redis://redis:6379/0"
		}
	}
	if len(env) > 0 {
		b.WriteString("    environment:\n")
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(b, "      %s: %q\n", k, env[k])
		}
	}
	if st.EnvFile != "" {
		fmt.Fprintf(b, "    # Salin %s menjadi .env lalu aktifkan baris berikut:\n    # env_file: %s\n", st.EnvFile, path.Join(path.Dir(st.EnvFile), ".env"))
	}
	if len(svcs) > 0 {
		b.WriteString("    depends_on:\n")
		for _, s := range svcs {
			fmt.Fprintf(b, "      - %s\n", s)
		}
	}
	b.WriteString("    restart: unless-stopped\n")
}

func writeBackingServices(b *strings.Builder, svcs []string) {
	var vols []string
	for _, s := range svcs {
		switch s {
		case "postgres":
			b.WriteString("  postgres:\n    image: postgres:16-alpine\n    environment:\n      POSTGRES_USER: app\n      POSTGRES_PASSWORD: app\n      POSTGRES_DB: app\n    volumes:\n      - pgdata:/var/lib/postgresql/data\n    restart: unless-stopped\n\n")
			vols = append(vols, "pgdata")
		case "mysql":
			b.WriteString("  mysql:\n    image: mysql:8.4\n    environment:\n      MYSQL_DATABASE: app\n      MYSQL_USER: app\n      MYSQL_PASSWORD: app\n      MYSQL_ROOT_PASSWORD: root\n    volumes:\n      - mysqldata:/var/lib/mysql\n    restart: unless-stopped\n\n")
			vols = append(vols, "mysqldata")
		case "mongodb":
			b.WriteString("  mongodb:\n    image: mongo:7\n    volumes:\n      - mongodata:/data/db\n    restart: unless-stopped\n\n")
			vols = append(vols, "mongodata")
		case "redis":
			b.WriteString("  redis:\n    image: redis:7-alpine\n    restart: unless-stopped\n\n")
		}
	}
	if len(vols) > 0 {
		b.WriteString("volumes:\n")
		for _, v := range vols {
			fmt.Fprintf(b, "  %s:\n", v)
		}
	}
}

// ---------- helper ----------

func header(b *strings.Builder, st analyzer.Stack) {
	fw := strings.Join(st.Frameworks, ", ")
	if fw == "" {
		fw = "-"
	}
	fmt.Fprintf(b, "# syntax=docker/dockerfile:1\n# Dibuat otomatis oleh RepoContainer (rule-based)\n# Runtime: %s %s | Framework: %s\n\n", st.Runtime, st.Version, fw)
}

// cmd mengubah perintah start menjadi instruksi CMD (exec form bila memungkinkan).
func cmd(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return `CMD ["sh", "-c", "echo 'Perintah start belum diketahui'"]`
	}
	if strings.ContainsAny(s, "&|;$<>") {
		q, _ := json.Marshal(s)
		return `CMD ["sh", "-c", ` + string(q) + `]`
	}
	parts := strings.Fields(s)
	quoted := make([]string, len(parts))
	for i, p := range parts {
		q, _ := json.Marshal(p)
		quoted[i] = string(q)
	}
	return "CMD [" + strings.Join(quoted, ", ") + "]"
}

func containerPort(st analyzer.Stack) int {
	if st.StaticSite || st.Runtime == "static" || st.Runtime == "php" {
		return 80
	}
	return st.Port
}

func hostPort(st analyzer.Stack) int {
	p := containerPort(st)
	if p == 80 {
		return 8080
	}
	return p
}

func imageName(a *analyzer.Analysis) string {
	n := strings.ToLower(a.Repo.Name)
	var b strings.Builder
	for _, r := range n {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "app"
	}
	return b.String()
}

func join(dir, file string) string {
	if dir == "" {
		return file
	}
	return path.Join(dir, file)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func ifStr(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}

func defaultStr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
