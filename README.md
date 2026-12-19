# RepoContainer

Sistem berbasis web yang menerima URL repositori publik **GitHub/GitLab**, lalu:

1. **Mengekstrak struktur file** lewat REST API GitHub/GitLab (tanpa `git clone`).
2. **Mendeteksi bahasa pemrograman** berdasarkan ekstensi dan ukuran file.
3. **Membaca file dependency** (`package.json`, `requirements.txt`, `pyproject.toml`, `go.mod`, `pom.xml`,
   `build.gradle`, `composer.json`, `Gemfile`, `Cargo.toml`, `*.csproj`, `.nvmrc`, `.env.example`, …).
4. **Menyimpulkan stack**: runtime & versi, framework, package manager, perintah build/start, port,
   folder aplikasi (monorepo), dan layanan pendukung (PostgreSQL, MySQL, MongoDB, Redis).
   Statistik bahasa dihitung seperti di GitHub: hanya bahasa pemrograman dan markup (HTML/CSS). File data
   dan konfigurasi (JSON, YAML, TOML, XML, SQL), Markdown, serta lockfile (`package-lock.json`, `yarn.lock`,
   `go.sum`, …) tidak dihitung.
   Beberapa file kode utama (entrypoint, server/app/index, db/config/settings) juga dibaca untuk mengambil
   **fakta dari kode**: port listen, nama env yang dibaca (`process.env.X`, `os.getenv`, `System.getenv`, …),
   dan host yang di-hardcode di URL koneksi (mis. `mongodb://…@mongo:27017` → service compose wajib bernama
   `mongo`). Fakta ini dikirim ke AI sebagai `stack.code` dan diperlakukan sebagai acuan.
   Env yang dibaca lewat fungsi pembungkus buatan repo (`env.GetEnv("APP_HOST", "localhost")`,
   `getEnv('PORT', '3000')`, `MustGetEnv("DB_URL")`, …) juga dikenali, beserta nilai default-nya. Karena
   pembungkus seperti ini biasa dipanggil di banyak file, hingga 16 file kode lain ikut dipindai khusus untuk
   env. Server yang alamat listen-nya diambil dari env dicatat (`code.listens`): port default-nya dipakai
   sebagai port aplikasi, dan host yang default-nya `localhost` memunculkan peringatan agar diisi `0.0.0.0`.
   Konfigurasi server Node yang ditulis sebagai objek (`Hapi.server({ port: 5000, host: 'localhost' })`,
   `fastify.listen({ … })`, `app.listen(3000, '127.0.0.1')`) juga dibaca. Host `localhost` yang tertulis
   langsung di kode (`code.hardHost`) tidak bisa diubah lewat env, jadi Dockerfile hasil generate menambal
   baris itu menjadi `0.0.0.0` dengan `sed` saat build. Repo aslinya tidak diubah, dan tambalannya dicatat
   di catatan hasil generate.
   Untuk Python juga dibaca:
   - objek aplikasi, termasuk *app factory* seperti `app = create_app()`;
   - perintah server di skrip start repo (`boot.sh`, `start.sh`, `entrypoint.sh`, `Procfile`, …), misalnya
     `gunicorn -b :5000 microblog:app` → port 5000, modul `microblog:app`.

   Versi Python diturunkan bila pin di `requirements.txt` terlalu lama:
   - Flask 1.0 / Jinja2 2.10 / Django 2.x → Python 3.8;
   - paket berekstensi C tanpa wheel Python 3.12 (`multidict` < 6.0.5, `greenlet` < 3.0, `numpy` < 1.26,
     `psycopg2-binary` < 2.9.9, …) → Python 3.11.
5. **Generate dengan AI**: ringkasan analisis (plus draf dari template internal) dikirim ke AI untuk
   menghasilkan `Dockerfile`, `.dockerignore`, `docker-compose.yml`, dan file pendukung lain. AI adalah
   satu-satunya mode generate; nama provider/model tidak ditampilkan ke pengguna.
6. **Memeriksa hasil** dengan linter sederhana (tag image, USER non-root, EXPOSE, exec-form CMD, dll).
7. **Validasi build sungguhan**: mengunduh source repositori, menaruh file hasil generate di atasnya, lalu
   menjalankan `docker build`. Jika gagal, log error dikirim ke AI untuk diperbaiki dan di-build ulang
   (maks. 3 percobaan). Log build tampil live di halaman web.
8. **Uji jalan (smoke test)**: setelah build lolos, aplikasi dijalankan (lewat `docker compose` bila ada,
   lengkap dengan database/Redis-nya), lalu sistem menunggu sampai aplikasi merespons HTTP. Jika aplikasi
   crash, membalas 5xx, atau CSS/JS/gambar halamannya gagal dimuat (tampilan rusak), log aplikasi dikirim ke
   AI untuk memperbaiki konfigurasinya. Halaman web menampilkan status tiap service, log aplikasi, dan tombol **Buka aplikasi** (membuka tab baru).
9. **Dokumentasi otomatis (`DOCKER.md`)**: setiap aplikasi yang lolos build dan terbukti berjalan mendapat
   dokumen panduan yang disusun dari hasil validasi nyata — lihat [Dokumentasi otomatis](#dokumentasi-otomatis).

## Arsitektur

```
Browser (web/)                      Server Go (main.go)
  │  POST /api/analyze {url}  ───►  repo      : ambil metadata + tree + isi file dependency (GitHub/GitLab API)
  │                                 analyzer  : statistik bahasa, parsing dependency, inferensi stack
  │  ◄── JSON analisis
  │  POST /api/generate       ───►  generator : draf template ──► AI ──► validasi + lint
  │  ◄── files + notes + lint                   (AI gagal / belum dikonfigurasi → pesan error)
  │  POST /api/zip            ───►  unduh semua file dalam .zip
  │  POST /api/validate       ───►  validator : unduh tarball ─► docker build ─► (gagal? log ─► AI fix ─► build ulang)
  │                                             └─ lolos ─► docker compose up / docker run ─► uji HTTP
  │                                                         (crash/5xx? log ─► AI fix ─► build & jalankan ulang)
  │  ◄── stream NDJSON (status, log build, hasil, file perbaikan, hasil uji jalan)
  │  DELETE /api/runs/{name}  ───►  hentikan & hapus container demo
```

## Validasi build

Aktif secara default lewat `docker-compose.yml`, yang me-mount `/var/run/docker.sock` sehingga RepoContainer
bisa menjalankan `docker build` memakai Docker di komputer Anda.

> **Peringatan keamanan:** akses ke `docker.sock` setara akses root ke host. Setelan ini aman untuk pemakaian
> lokal, tetapi **jangan di-deploy publik** dengan setelan ini. Untuk mematikan: `BUILD_VALIDATION=false`
> di `.env` dan hapus mount `docker.sock` di `docker-compose.yml`.

| Variabel | Default | Keterangan |
|---|---|---|
| `BUILD_VALIDATION` | `true` (via compose) | aktif/nonaktif |
| `BUILD_TIMEOUT` | `10m` | batas waktu per `docker build` |
| `BUILD_MAX_ATTEMPTS` | `3` | build awal + perbaikan AI |
| `RUN_APP` | `true` | uji jalan container setelah build lolos (`false` untuk mematikan) |
| `RUN_WAIT` | `90s` | batas waktu menunggu aplikasi merespons HTTP |
| `RUN_TTL` | `15m` | container demo dihapus otomatis setelah ini |
| `RUN_MAX` | `3` | jumlah container demo yang boleh hidup bersamaan (yang tertua dihentikan) |
| `RUN_PUBLIC_HOST` | `localhost` | host untuk link "Buka aplikasi" |
| `RUN_NETWORK` | deteksi otomatis | jaringan Docker untuk container demo |

Catatan: hanya satu validasi berjalan pada satu waktu; image hasil validasi dihapus otomatis, tetapi build
cache Docker tetap tersimpan (bersihkan dengan `docker builder prune` bila perlu).

### Uji jalan

- **Mode compose** (jika hasil generate berisi `docker-compose.yml`): stack dijalankan dengan
  `docker compose up` memakai image yang baru divalidasi (tanpa build ulang) lewat file override sementara.
  Database/Redis yang dibutuhkan ikut dinyalakan; `environment`, `command`, dan `env_file` dari compose
  ikut diuji. Override mencabut `container_name`, `restart`, bind mount, dan mount `docker.sock`, serta
  memindahkan semua port ke `127.0.0.1` dengan port acak (tidak bentrok dengan port yang sudah terpakai).
  Bind mount relatif pada layanan pendukung (mis. `./mongo-init.js:/docker-entrypoint-initdb.d/…`) tidak bisa
  dipakai lewat `docker.sock`, karena daemon me-resolve path di host, tempat folder sumber sementara tidak ada.
  Karena itu file tersebut disalin ke image turunan sementara (`FROM <image>` + `COPY`). Hasilnya sama dengan
  bind mount di komputer pengguna, dan image itu ikut dihapus saat demo berhenti.
- **Mode container** (tanpa compose): `docker run` untuk `Dockerfile` di root / Dockerfile pertama. Port
  diambil dari `EXPOSE`; env `PORT` diisi dengan port yang sama.
- **Env**: diambil dari `.env.example` / `.env.sample` / `.env.template` / `.env` di repositori. Variabel
  wajib (`${VAR:?}`) yang kosong dan secret yang kosong/placeholder (`changethis`, `<your-token>`, …) diisi
  nilai demo acak `rc-demo-…`; password infrastruktur yang kosong (`DB_PASSWORD=`, `REDIS_PASSWORD=`)
  dibiarkan kosong. Env milik RepoContainer sendiri (API key, `GITHUB_TOKEN`) tidak pernah diteruskan.
- Container dibatasi 1 GB RAM, 2 CPU, 512 proses, `no-new-privileges`.
- Aplikasi dianggap **hidup** jika membalas HTTP ke `/` (termasuk 404). Container yang mati, tidak merespons
  sampai `RUN_WAIT`, atau membalas 5xx dianggap gagal selama perbaikan AI masih tersisa: log aplikasi (dan
  isi halaman error / log database yang gagal start) dikirim ke AI. Pada percobaan terakhir, aplikasi yang
  membalas 5xx tetap dibiarkan hidup agar bisa diperiksa.
- **Redirect**: jika `/` dialihkan (mis. `302 → /auth/login`), status yang dilaporkan adalah status halaman
  tujuan. Halaman tujuan yang membalas 5xx juga dianggap gagal.
- **API tanpa halaman `/`**: jika `/` membalas 404, RepoContainer mencoba hingga 40 endpoint GET:
  - route dari kode, digabung dengan prefix grup/router (mis. `r.Group("/api")` + `Group("/articles")` →
    `/api/articles`);
  - path umum (`/docs`, `/swagger`, `/health`, `/actuator/health`, …).

  Endpoint pertama yang membalas 2xx dipakai untuk link **Buka aplikasi** dan alamat di `DOCKER.md`. Route
  yang namanya mengubah data (logout/delete/reset) tidak dicoba.
- **Cek tampilan (aset)**: jika `/` mengembalikan HTML, RepoContainer mengikuti redirect di host yang sama, lalu
  mengambil hingga 15 CSS/JS/gambar/ikon yang dirujuk halaman (aset di domain lain/CDN dilewati). Aset
  dianggap gagal jika:
  - membalas 4xx/5xx; atau
  - file CSS/JS ternyata dijawab HTML, yaitu fallback SPA `try_files … /index.html` untuk file yang tidak ada.

  Jika ada yang gagal, halaman dianggap tampil rusak, dan daftar URL gagal beserta awalan path yang sama
  (mis. `/nama-repo/`) dikirim ke AI untuk diperbaiki. Pada percobaan terakhir aplikasi tetap dibiarkan hidup
  dengan peringatan "tampilan rusak", dan `DOCKER.md` tidak dibuat.
- **Perbaikan AI yang tidak mengubah apa pun**: jika AI menulis catatan perbaikan tetapi isi file yang
  dikembalikan identik, AI diminta ulang sekali. Jika tetap identik, validasi berhenti dengan pesan jelas,
  tanpa membangun ulang hal yang sama. Log menampilkan file mana yang benar-benar diubah AI.
- **Gangguan jaringan saat build**: jika bagian akhir log build menunjukkan gangguan jaringan (unduhan PyPI/npm
  timeout, `ECONNRESET`, DNS gagal, registry 502/503/504/429), build yang sama diulang otomatis sekali setelah
  5 detik, tanpa memakai jatah perbaikan AI. Layer yang sudah selesai diambil dari cache. Pengulangan ditandai
  "(diulang setelah gangguan jaringan)" di daftar build. Jika gagal lagi, baru log dikirim ke AI. Build yang
  melebihi `BUILD_TIMEOUT` tidak diulang.
- **Alamat localhost yang di-hardcode**: demo biasanya memakai port host acak. Masalahnya, banyak repo memanggil
  backend dari halaman lewat alamat tetap, mis. `XMLHttpRequest` ke `http://localhost:10001/register`. Di port
  acak, halaman tampil tetapi form/API-nya diam saja. Karena itu RepoContainer mencari alamat
  `http://localhost:PORT` / `127.0.0.1:PORT` di kode yang berjalan di browser:
  - yang diperiksa: HTML/template, komponen `.vue/.svelte/.jsx/.tsx`, JS/TS frontend, dan env publik seperti
    `VITE_*`, `REACT_APP_*`, `NEXT_PUBLIC_*`;
  - yang dilewati: file backend (Express/`listen`), file tes/konfigurasi, komentar, `console.log`, dan
    `node_modules`.

  Jika port itu milik salah satu service (port container sama, atau compose memetakan port host itu) dan masih
  kosong di host, demo dipasang di port yang sama (`127.0.0.1:10001:10001`). Hasil uji jalan dan `DOCKER.md`
  menyebut file dan barisnya, serta menyarankan path relatif. Jika port sedang dipakai (container lain atau
  program di luar Docker), atau `RUN_PUBLIC_HOST` bukan localhost, demo tetap memakai port acak dengan
  peringatan bahwa fitur itu tidak akan jalan.
- **Base path**: jika situs disajikan di sub-path (mis. `/` dialihkan ke `/nama-repo/`), link **Buka aplikasi**
  dan alamat di `DOCKER.md` langsung menuju path itu.
- Database dimulai kosong; migrasi berjalan jika konfigurasi hasil generate menjalankannya (AI diminta
  menjalankan perintah migrasi saat container start).
- Container, volume, dan jaringan demo dihapus saat tombol **Hentikan**, saat validasi **dibatalkan**, setelah
  `RUN_TTL`, atau saat RepoContainer start ulang.
- Validasi berjalan satu per satu. Permintaan baru menunggu hingga 20 detik agar validasi yang baru dibatalkan
  sempat membersihkan diri, lalu ditolak dengan pesan "validasi lain sedang berjalan".

Yang juga dideteksi analyzer agar build/run tidak gagal: folder output Vite/Vue di luar folder aplikasi
(`build.outDir`); **base path** situs, seperti yang umum untuk GitHub Pages: `basePath`/`assetPrefix` di
`next.config.*`, `base` di `vite.config.*`, `publicPath` di `vue.config.js`, atau `homepage` di `package.json`
CRA. AI lalu diminta menaruh hasil build di `/usr/share/nginx/html/<base>/` dan mengalihkan `/` ke sana.
Next.js dengan `output: "export"` diperlakukan sebagai situs statis (folder `out/` disajikan Nginx), karena
`next start` tidak bisa dipakai untuk mode itu. Juga dideteksi: port Go dari kode (`r.Run(":3333")`), build context dari compose, git submodule (isinya
tidak ikut di arsip source), dan versi PHP runtime untuk Composer.

### Dokumentasi otomatis

Jika semua Dockerfile lolos build dan (bila uji jalan aktif) aplikasinya merespons HTTP, RepoContainer
menambahkan `DOCKER.md` ke daftar file. File ini tampil terformat di halaman web (tombol **Lihat sumber**
untuk Markdown mentahnya) dan ikut masuk unduhan .zip. Isinya:

- status terverifikasi (HTTP status, waktu start, cara dijalankan),
- ringkasan stack/komponen, layanan pendukung, dan alamat aplikasi,
- daftar file hasil generate beserta fungsinya, dan langkah menjalankan (`cp .env.example .env`, `docker compose up`),
- tabel service (sumber image, port host → container, hasil uji),
- tabel variabel lingkungan (wajib/tidak, asal nilainya) — **nilai secret tidak pernah dicantumkan** dan password
  di URL disamarkan (`postgres:***@`),
- perintah migrasi yang terdeteksi dan info volume data,
- hasil validasi (waktu build, ukuran image, jumlah percobaan) dan riwayat perbaikan AI,
- catatan analisis dan troubleshooting.

Semua isinya disusun dari file hasil generate dan hasil uji nyata (bukan ditulis bebas oleh AI), sehingga selalu
sesuai dengan yang benar-benar dijalankan. Aplikasi yang gagal build atau gagal berjalan tidak mendapat dokumen ini.

## Struktur kode

| Folder | Isi |
|---|---|
| `internal/repo` | Klien GitHub & GitLab (parse URL, tree, raw file) |
| `internal/analyzer` | Deteksi bahasa, parser dependency, inferensi stack |
| `internal/generator` | Draf template, prompt & validasi output AI, linter Dockerfile |
| `internal/llm` | Klien generik API chat kompatibel OpenAI |
| `web/` | Frontend HTML/CSS/JS (di-embed ke binary) |

## Menjalankan RepoContainer

RepoContainer dibuild dan dijalankan sepenuhnya di dalam Docker, jadi Go tidak perlu terpasang.

### 1. Prasyarat

| Kebutuhan | Minimum | Catatan |
|---|---|---|
| Docker | Docker Desktop (Windows/macOS) atau Docker Engine 24+ (Linux) | daemon harus menyala |
| Docker Compose | v2.24.4+ | override uji jalan memakai tag `!reset`/`!override`; cek dengan `docker compose version` |
| RAM | 2 GB + swap 2–4 GB (repo kecil); **4 GB disarankan** | `docker build` repo Java/Spring, Next.js, atau monorepo bisa butuh 1–2 GB |
| Disk kosong | 25–30 GB | image base, build cache, dan volume demo |
| Internet | – | API GitHub/GitLab, unduhan source repo, pull image, API AI |
| API key AI | wajib | DeepSeek (resmi atau lewat gateway) atau provider lain yang kompatibel OpenAI |

### 2. Siapkan konfigurasi

Salin file contoh menjadi `.env`. Isi key **hanya** di `.env`, jangan di `.env.example`.

Windows (PowerShell):
```powershell
Copy-Item .env.example .env
notepad .env
```

Linux/macOS:
```bash
cp .env.example .env
nano .env
```

Isi minimal:

```dotenv
# Wajib: tanpa ini tombol "Generate dengan AI" nonaktif
DEEPSEEK_API_KEY=<api key Anda>
# Hanya bila memakai gateway (mis. SumoPod) — base URL sebelum /chat/completions dan nama model persis dari dashboard
# DEEPSEEK_BASE_URL=https://gateway.contoh.com/v1
# DEEPSEEK_MODEL=nama-model-dari-gateway

# Sangat disarankan: tanpa token, analisis GitHub dibatasi 60 request/jam per IP
GITHUB_TOKEN=<personal access token GitHub, cukup akses baca publik>
```

Semua variabel yang tersedia:

| Variabel | Default | Fungsi |
|---|---|---|
| `DEEPSEEK_API_KEY` | – | key AI (wajib, kecuali memakai `LLM_*`) |
| `DEEPSEEK_BASE_URL` | `https://api.deepseek.com` | alamat API / gateway |
| `DEEPSEEK_MODEL` | `deepseek-chat` | nama model |
| `LLM_BASE_URL`, `LLM_MODEL`, `LLM_API_KEY` | – | alternatif: provider lain yang kompatibel OpenAI |
| `GITHUB_TOKEN` | – | menaikkan batas API GitHub ke 5000 request/jam |
| `GITLAB_TOKEN` | – | token GitLab (opsional) |
| `GITLAB_HOSTS` | – | host GitLab self-hosted, dipisah koma |
| `PORT` | `8080` | port di dalam container RepoContainer |
| `BUILD_VALIDATION` | `true` (via compose) | validasi `docker build` sungguhan |
| `BUILD_TIMEOUT` | `10m` | batas waktu per build |
| `BUILD_MAX_ATTEMPTS` | `3` | build awal + perbaikan AI |
| `RUN_APP` | `true` | uji jalan setelah build lolos |
| `RUN_WAIT` | `90s` | batas waktu menunggu aplikasi merespons HTTP |
| `RUN_TTL` | `15m` | demo dihapus otomatis setelah ini |
| `RUN_MAX` | `3` | jumlah demo hidup bersamaan (yang tertua dihentikan) |
| `RUN_PUBLIC_HOST` | `localhost` | host pada link **Buka aplikasi** |
| `RUN_NETWORK` | deteksi otomatis | jaringan Docker untuk demo |

Key dan token hanya dibaca server. Nilainya tidak tampil di halaman web dan tidak diteruskan ke container demo.

### 3. Build & jalankan

```powershell
docker compose up --build -d
```

Saat build, tahap pertama menjalankan `go vet` dan seluruh unit test. Jika ada tes yang gagal, image tidak dibuat.

### 4. Pastikan berjalan

```powershell
docker compose ps
```
```powershell
docker compose logs repocontainer
```

Log start yang sehat kira-kira seperti ini:

```
RepoContainer berjalan di http://localhost:8080
  provider deepseek : siap (model …)
  provider custom   : belum dikonfigurasi
  validasi build    : true (Docker 29.x)
  uji jalan (run)   : true (container dihapus setelah 15m0s)
```

- `provider … : belum dikonfigurasi` untuk semua provider berarti key AI belum terisi atau `.env` belum terbaca.
  Perbaiki `.env`, lalu jalankan `docker compose up -d`.
- `validasi build : false` berarti `docker.sock` tidak ter-mount atau Docker tidak berjalan.

Cek cepat: http://localhost:8080/healthz membalas `ok`. Status fitur ada di http://localhost:8080/api/features.

### 5. Cara pakai

Buka http://localhost:8080, lalu:

1. **URL repositori**: tempel URL repo publik GitHub/GitLab (atau klik salah satu contoh), lalu klik **Analisis**.
2. **Hasil analisis**: periksa stack, port, layanan pendukung, dan peringatan.
3. **Generate dengan AI**: Dockerfile, `.dockerignore`, `docker-compose.yml`, dan file pendukung dibuat oleh AI.
4. **Validasi build**: centang perbaikan otomatis dan uji jalan, lalu klik **Uji build & jalankan**.
   - Log build tampil live.
   - Selama validasi berjalan, tombol **Batalkan** menghentikan prosesnya: `docker build`, uji jalan container,
     atau perbaikan AI. Image, container, network dan volume demo dihapus oleh server.
   - Agar tidak terpencet tak sengaja, pembatalan selalu lewat dialog konfirmasi:
     - dialog menampilkan tahap yang sedang berjalan;
     - fokus awal ada di **Lanjutkan validasi**, dan Esc atau Enter tidak membatalkan;
     - **Ya, batalkan** baru aktif 0,7 detik setelah dialog muncul;
     - menutup atau me-refresh tab saat validasi berjalan juga meminta konfirmasi browser.
   - File hasil perbaikan AI sejauh ini tetap disimpan.
   - Jika berhasil, klik **Buka aplikasi** (tab baru) dan baca `DOCKER.md` yang ditambahkan ke daftar file.
   - **Hentikan** menghapus demo lebih awal.
5. **Unduh semua (.zip)**, lalu salin isinya ke root repositori Anda.

Hanya satu validasi berjalan pada satu waktu. Permintaan lain mendapat pesan "validasi lain sedang berjalan".

### Memperbarui setelah mengubah kode atau `.env`

| Perubahan | Perintah |
|---|---|
| hanya `.env` | `docker compose up -d` (container dibuat ulang dengan env baru) |
| kode Go / `web/` | `docker compose up --build -d` |
| hanya menjalankan tes tanpa restart | `docker compose build` |

Restart RepoContainer **menghapus semua demo yang sedang hidup**, karena container, volume, dan jaringan
`rc-run-*` dibersihkan saat start. Tunggu demo yang masih dipakai selesai dulu.

### Menghentikan & membersihkan

```powershell
docker compose down
```

Bersihkan build cache validasi bila disk menipis:
```powershell
docker builder prune -f --filter "until=24h"
```

Image dan container demo sudah dihapus otomatis. Bila RepoContainer dimatikan paksa saat demo hidup, sisanya
dibersihkan pada start berikutnya.

### Mode ringan (tanpa validasi build)

Untuk analisis dan generate saja, tanpa akses Docker (misalnya di mesin yang tidak boleh memberi akses `docker.sock`):

1. Isi `BUILD_VALIDATION=false` di `.env`.
2. Hapus baris `- /var/run/docker.sock:/var/run/docker.sock` di `docker-compose.yml`.
3. Jalankan `docker compose up --build -d`. Kartu validasi tampil dengan keterangan "tidak tersedia".

### Menjalankan di VM / server Linux

Akses `docker.sock` setara **root** di VM tersebut, jadi jangan buka RepoContainer ke internet.

1. Pasang Docker Engine dan plugin Compose, lalu salin folder proyek ke VM.
2. Ikat port hanya ke localhost VM. Ubah `ports` di `docker-compose.yml`:
   ```yaml
       ports:
         - "127.0.0.1:8080:8080"
   ```
3. Untuk VM 2 GB, tambahkan swap dan batasi demo di `.env`:
   ```dotenv
   RUN_MAX=1
   RUN_TTL=10m
   ```
4. Jalankan `docker compose up --build -d`, lalu akses dari komputer Anda lewat tunnel SSH:
   ```bash
   ssh -L 8080:localhost:8080 user@ip-vm
   ```
   Buka http://localhost:8080 di komputer Anda.
5. Demo aplikasi juga hanya listen di `127.0.0.1` VM dengan port acak. Port tersebut terlihat di link **Buka aplikasi**.
   Ada dua cara membukanya:
   - tunnel port itu juga: `ssh -L <port>:localhost:<port> user@ip-vm`;
   - pakai proxy SOCKS (`ssh -D 1080 user@ip-vm`) di browser, sehingga semua link `localhost` diarahkan ke VM.

### Troubleshooting

| Gejala | Penyebab & solusi |
|---|---|
| Tombol **Generate dengan AI** nonaktif | key AI belum diisi atau `.env` tidak terbaca. Isi `DEEPSEEK_API_KEY` lalu `docker compose up -d` |
| "AI generator gagal: …" | key salah, saldo/kuota habis, atau base URL/model gateway salah. Cek `.env` dan dashboard provider |
| Analisis gagal / rate limit GitHub | isi `GITHUB_TOKEN`. Sisa kuota terlihat di header `X-RateLimit-Remaining` dari panggilan API biasa; angka `used` dari endpoint `/rate_limit` bisa tetap 0 dan tidak bisa dijadikan patokan |
| Analisis berhenti di "Masih memproses…" lalu `context deadline exceeded` | koneksi ke GitHub/GitLab putus diam-diam. Setiap permintaan punya batas 20 detik, lalu dicoba ulang lewat koneksi baru (maks. 3 kali, total di bawah 90 detik analisis). Jika masih gagal, pesan error menyebut host yang tidak membalas; cek jaringan/proxy/VPN |
| "Aplikasi hanya listen di localhost:PORT … uji dihentikan lebih awal" | log aplikasi menunjukkan server hanya listen di loopback container (mis. `Server berjalan pada http://localhost:5000`). Uji jalan dihentikan setelah sekitar 8 detik tanpa respons, tidak menunggu batas 90 detik. Jika host tertulis langsung di kode, env `HOST` tidak berpengaruh: baris kodenya perlu ditambal saat build |
| Validasi lama di "Mengunduh source repositori…" | unduhan yang tidak menerima data selama 45 detik dianggap macet, lalu diulang lewat koneksi baru (maks. 3 kali). Unduhan yang terputus di tengah juga diulang. 404 dan arsip tidak valid tidak diulang |
| Generate/perbaikan AI menggantung | setiap panggilan AI membuka koneksi baru, jadi koneksi lama yang mati tidak terpakai. Gangguan koneksi dalam 10 detik pertama (DNS, koneksi ditolak/direset sebelum ada balasan) diulang sekali. Kegagalan setelah itu tidak diulang karena AI mungkin sudah memproses dan menagih permintaannya |
| "Validasi build tidak tersedia" | Docker Desktop belum menyala atau `docker.sock` tidak ter-mount |
| `failed to solve … go test` saat `docker compose up --build` | ada unit test gagal. Lihat output di atasnya; image lama tetap dipakai |
| Port 8080 sudah dipakai | ganti `ports` menjadi mis. `"8081:8080"` lalu buka http://localhost:8081 |
| Build repo besar sangat lambat / OOM | tambah RAM/swap, naikkan `BUILD_TIMEOUT`, turunkan `RUN_MAX` |
| Disk penuh | `docker builder prune -f`, `docker image prune -f` |

## Konfigurasi AI

| Provider | Variabel | Default model |
|---|---|---|
| DeepSeek | `DEEPSEEK_API_KEY` | `deepseek-chat` |
| Lainnya (OpenAI-compatible) | `LLM_BASE_URL`, `LLM_MODEL`, `LLM_API_KEY` | – |

Base URL & model bisa diganti lewat `DEEPSEEK_BASE_URL` dan `DEEPSEEK_MODEL` — misalnya untuk memakai DeepSeek
lewat gateway seperti SumoPod (isi base URL sebelum `/chat/completions` dan nama model persis dari dashboard gateway).

Konfigurasi AI hanya ada di server (`.env`). Halaman web tidak menampilkan nama provider/model dan tidak
menyediakan pilihan generator atau input API key; respons API juga tidak memuat nama model, dan pesan error
dari provider disamarkan. Jika AI belum dikonfigurasi, tombol **Generate dengan AI** dinonaktifkan dengan
pesan petunjuk; jika AI gagal merespons, pengguna mendapat pesan error (tanpa fallback ke template).

`GITHUB_TOKEN` disarankan: tanpa token GitHub membatasi 60 request/jam per IP.

## API

| Method | Path | Body | Keterangan |
|---|---|---|---|
| POST | `/api/analyze` | `{"url": "..."}` | hasil analisis repositori |
| POST | `/api/generate` | `{"analysis": {...}}` | file hasil generate AI (`503` jika AI belum dikonfigurasi, `502` jika AI gagal) |
| POST | `/api/zip` | `{"name": "...", "files": [...]}` | unduhan .zip |
| GET | `/api/features` | – | status ketersediaan AI, validasi build & uji jalan |
| POST | `/api/validate` | `{"analysis": {...}, "files": [...], "autoFix": true, "run": true}` | stream NDJSON hasil `docker build` + uji jalan |
| DELETE | `/api/runs/{name}` | – | hentikan & hapus container demo |

## Keterbatasan

- Hanya repositori **publik**.
- Repositori sangat besar bisa terpotong (batas API tree GitHub ±100.000 entri, GitLab dibatasi 5.000 entri).
- Uji jalan hanya memeriksa `/`; fitur di balik login atau endpoint lain tidak diuji. Nilai secret demo
  bukan untuk produksi.
- Tanpa `GITHUB_TOKEN`, analisis GitHub dibatasi 60 request/jam per IP (unduhan source untuk validasi tidak memakai kuota ini).
