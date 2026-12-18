// RepoContainer — logika frontend (tanpa framework)
const $ = (id) => document.getElementById(id);
const state = { analysis: null, result: null, active: 0 };

const LANG_COLORS = {
  JavaScript: "#f1e05a", TypeScript: "#3178c6", Python: "#3572A5", Go: "#00ADD8", Java: "#b07219",
  Kotlin: "#A97BFF", PHP: "#4F5D95", Ruby: "#701516", Rust: "#dea584", "C#": "#178600", HTML: "#e34c26",
  CSS: "#563d7c", SCSS: "#c6538c", Vue: "#41b883", Svelte: "#ff3e00", Shell: "#89e051", Dart: "#00B4AB",
  "C++": "#f34b7d", C: "#555555", Markdown: "#083fa1", JSON: "#8a8a8a", YAML: "#cb171e", Blade: "#f7523f",
};
const color = (n) => LANG_COLORS[n] || "#8b95a7";
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

async function api(path, body) {
  const res = await fetch(path, {
    method: body ? "POST" : "GET",
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (path === "/api/zip") {
    if (!res.ok) throw new Error("Gagal membuat zip");
    return res.blob();
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data;
}

function busy(btn, on, label) {
  btn.disabled = on;
  if (on) { btn.dataset.label = btn.textContent; btn.innerHTML = `<span class="spinner"></span>${label}`; }
  else btn.textContent = btn.dataset.label || btn.textContent;
}

function showErr(el, msg) { el.textContent = msg || ""; el.hidden = !msg; }

// Panel status live: pesan bisa diganti kapan saja, timer jalan terus.
function liveStatus(el) {
  const t0 = Date.now();
  let msg = "", sub = "";
  const render = () => {
    const s = Math.floor((Date.now() - t0) / 1000);
    const mm = s >= 60 ? `${Math.floor(s / 60)}m ${s % 60}d` : `${s} dtk`;
    el.innerHTML = `<span class="spinner"></span><span class="msg">${esc(msg)}<small>${esc(sub)}</small></span><span class="time">${mm}</span>`;
  };
  el.hidden = false;
  const timer = setInterval(render, 1000);
  return {
    set(m, d = "") { msg = m; sub = d; render(); },
    stop() { clearInterval(timer); el.hidden = true; el.innerHTML = ""; },
  };
}

// Panel progres dengan spinner, pesan bertahap, dan penghitung waktu.
// steps: [[detikMulai, judul, keterangan], ...]
function startProgress(el, steps) {
  const t0 = Date.now();
  const render = () => {
    const s = Math.floor((Date.now() - t0) / 1000);
    const step = steps.filter((x) => s >= x[0]).pop();
    el.innerHTML = `<span class="spinner"></span>
      <span class="msg">${esc(step[1])}<small>${esc(step[2])}</small></span>
      <span class="time">${s} dtk</span>`;
  };
  render();
  el.hidden = false;
  const timer = setInterval(render, 1000);
  return () => { clearInterval(timer); el.hidden = true; el.innerHTML = ""; };
}

function alertList(cls, items) {
  if (!items || !items.length) return "";
  return `<div class="alert ${cls}"><ul>${items.map((w) => `<li>${esc(w)}</li>`).join("")}</ul></div>`;
}

// ---------- Langkah 1: analisis ----------
$("analyzeForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("analyzeBtn");
  showErr($("analyzeErr"));
  busy(btn, true, "Menganalisis…");
  $("resultCard").hidden = true;
  $("validateCard").hidden = true;
  resetValidation();
  const stop = startProgress($("analyzeStatus"), [
    [0, "Mengambil struktur file…", "Membaca daftar file lewat API GitHub/GitLab"],
    [3, "Membaca file dependency…", "package.json, requirements.txt, go.mod, pom.xml, dll."],
    [10, "Masih memproses…", "Repositori besar butuh waktu lebih lama"],
  ]);
  try {
    state.analysis = await api("/api/analyze", { url: $("repoUrl").value });
    stop();
    renderAnalysis(state.analysis);
  } catch (err) {
    stop();
    showErr($("analyzeErr"), err.message);
  } finally {
    busy(btn, false);
  }
});

document.querySelectorAll("[data-url]").forEach((b) =>
  b.addEventListener("click", () => { $("repoUrl").value = b.dataset.url; $("repoUrl").focus(); })
);

function renderAnalysis(a) {
  const r = a.repo;
  const size = a.stats.sizeKnown ? ` · ${(a.stats.totalBytes / 1024 / 1024).toFixed(2)} MB` : "";
  $("repoMeta").innerHTML = `
    <a href="${esc(r.url)}" target="_blank" rel="noopener">${esc(r.fullName)}</a>
    <span>${esc(r.provider)} · branch <code>${esc(r.branch)}</code></span>
    <span>${a.stats.files} file · ${a.stats.dirs} folder${size}</span>
    <span>★ ${r.stars}</span>
    ${r.description ? `<span class="desc">${esc(r.description)}</span>` : ""}`;
  $("warnings").innerHTML = alertList("warn", a.warnings);

  const langs = a.languages.filter((l) => l.percent >= 0.1);
  $("langBar").innerHTML = langs.map((l) => `<span title="${esc(l.name)} ${l.percent.toFixed(1)}%" style="width:${l.percent}%;background:${color(l.name)}"></span>`).join("");
  $("langLegend").innerHTML = langs.slice(0, 10).map((l) =>
    `<li><i style="background:${color(l.name)}"></i>${esc(l.name)} <small>${l.percent.toFixed(1)}% · ${l.files} file</small></li>`).join("");

  const s = a.stack;
  const chips = (arr) => (arr && arr.length ? arr.map((x) => `<span class="chip">${esc(x)}</span>`).join("") : "–");
  const rows = [
    ["Bahasa utama", esc(a.primaryLanguage || "–")],
    ["Runtime", esc(s.runtime ? `${s.runtime} ${s.version || ""}` : "tidak dikenali")],
    ["Folder aplikasi", `<code>${esc(s.appDir || "/ (root)")}</code>`],
    ["Framework", chips(s.frameworks)],
    ["Package manager", esc(s.packageManager || s.buildTool || "–")],
    ["Perintah build", s.buildCommand ? `<code>${esc(s.buildCommand)}</code>` : "–"],
    ["Perintah start", s.startCommand ? `<code>${esc(s.startCommand)}</code>` : (s.staticSite ? "Nginx (situs statis)" : "–")],
    ["Entrypoint", s.entrypoint ? `<code>${esc(s.entrypoint)}</code>` : "–"],
    ["Port", s.port || "–"],
    ["Layanan pendukung", chips(s.services)],
  ];
  $("stackTable").innerHTML = rows.map(([k, v]) => `<tr><th>${k}</th><td>${v}</td></tr>`).join("");

  const comps = a.components || [];
  $("components").innerHTML = comps.length >= 2 ? `
    <h3>Komponen monorepo (${comps.length})</h3>
    <div class="table-scroll"><table class="grid-table">
      <thead><tr><th>Folder</th><th>Runtime</th><th>Framework</th><th>Start</th><th>Port</th></tr></thead>
      <tbody>${comps.map((c) => `<tr>
        <td><code>${esc(c.appDir)}</code></td>
        <td>${esc(c.runtime)} ${esc(c.version)}</td>
        <td>${chips(c.frameworks)}</td>
        <td>${c.staticSite ? "Nginx (statis)" : `<code>${esc(c.startCommand || "–")}</code>`}</td>
        <td>${c.port || "–"}</td></tr>`).join("")}</tbody>
    </table></div>` : "";

  $("depList").innerHTML = a.dependencyFiles.length
    ? a.dependencyFiles.map((d) => `
      <details>
        <summary><code>${esc(d.path)}</code> ${d.runtime ? `<span class="chip">${esc(d.runtime)}</span>` : ""}</summary>
        <div class="body">
          ${d.frameworks && d.frameworks.length ? `<div>Framework: ${chips(d.frameworks)}</div>` : ""}
          ${d.packages && d.packages.length ? `<div>Package (${d.packages.length}): ${d.packages.slice(0, 25).map(esc).join(", ")}${d.packages.length > 25 ? ", …" : ""}</div>` : ""}
          ${d.excerpt ? `<pre>${esc(d.excerpt)}</pre>` : ""}
        </div>
      </details>`).join("")
    : "<p>Tidak ada file dependency yang dikenali.</p>";

  $("treeView").textContent = a.tree;
  $("analysisCard").hidden = false;
  $("generateCard").hidden = false;
  $("analysisCard").scrollIntoView({ behavior: "smooth", block: "start" });
}

// ---------- Langkah 3: generate dengan AI ----------
$("generateBtn").addEventListener("click", async () => {
  if (!state.analysis) return;
  const btn = $("generateBtn");
  showErr($("generateErr"));
  busy(btn, true, "Menunggu AI…");
  $("resultCard").hidden = true; // sembunyikan hasil lama agar tidak tertukar
  $("validateCard").hidden = true;
  resetValidation();
  const stop = startProgress($("generateStatus"), [
    [0, "Mengirim ringkasan analisis ke AI…", "Biasanya selesai dalam 5–20 detik"],
    [4, "AI sedang menyusun Dockerfile & konfigurasi…", "Biasanya selesai dalam 5–20 detik"],
    [20, "Masih menunggu jawaban AI…", "Repositori kompleks/monorepo bisa lebih lama"],
    [60, "AI lambat merespons…", "Mohon tunggu, batas waktu 4 menit"],
  ]);
  try {
    state.result = await api("/api/generate", { analysis: state.analysis });
    stop();
    state.active = 0;
    renderResult(state.result);
    $("resultCard").scrollIntoView({ behavior: "smooth", block: "start" });
  } catch (err) {
    stop();
    showErr($("generateErr"), err.message);
  } finally {
    busy(btn, false);
  }
});

function renderResult(r) {
  $("sourceBadge").textContent = "dibuat oleh AI";
  $("resultWarnings").innerHTML = alertList("warn", r.warnings);
  $("tabs").innerHTML = r.files.map((f, i) =>
    `<button type="button" role="tab" aria-selected="${i === state.active}" data-i="${i}">${esc(f.path)}</button>`).join("");
  $("tabs").querySelectorAll("button").forEach((b) => b.addEventListener("click", () => { state.active = +b.dataset.i; renderResult(r); }));
  const f = r.files[state.active];
  $("filePath").textContent = f.path;
  $("code").textContent = f.content;
  // File Markdown (mis. DOCKER.md) ditampilkan terformat; tombol untuk melihat sumbernya.
  const isMd = f.path.toLowerCase().endsWith(".md");
  const rendered = isMd && !state.mdSource;
  $("mdToggle").hidden = !isMd;
  $("mdToggle").textContent = rendered ? "Lihat sumber" : "Lihat terformat";
  $("mdView").hidden = !rendered;
  $("code").hidden = rendered;
  if (rendered) $("mdView").innerHTML = renderMarkdown(f.content);
  $("tabs").querySelectorAll("button").forEach((b) => b.classList.toggle("doc", r.files[+b.dataset.i].path.endsWith(".md")));
  $("notes").textContent = r.notes || "–";
  $("lint").innerHTML = r.lint && r.lint.length
    ? `<h3>Pemeriksaan praktik terbaik</h3>${alertList("warn", r.lint)}`
    : `<p class="lint-ok">✓ Lolos pemeriksaan praktik terbaik dasar.</p>`;
  $("resultCard").hidden = false;
  $("validateCard").hidden = false;
}

// renderMarkdown: renderer Markdown kecil untuk dokumentasi buatan RepoContainer
// (judul, paragraf, daftar, tabel, blok kode, kutipan, kode inline, tebal, link).
// Semua teks di-escape dulu, jadi aman dari HTML di dalam isi file.
function renderMarkdown(md) {
  const inline = (s) => esc(s)
    .replace(/`([^`]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
    .replace(/\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>')
    .replace(/\[([^\]]+)\]\(#[^)\s]*\)/g, "$1");
  const cells = (row) => row.trim().replace(/^\||\|$/g, "").split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, "|"));
  const lines = md.replace(/\r\n/g, "\n").split("\n");
  const out = [];
  let list = null;
  const closeList = () => { if (list) { out.push(`</${list}>`); list = null; } };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const t = line.trim();
    if (t.startsWith("<!--")) continue;
    if (t.startsWith("```")) {
      closeList();
      const code = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith("```"); i++) code.push(lines[i].replace(/^ {3}/, ""));
      out.push(`<pre><code>${esc(code.join("\n"))}</code></pre>`);
      continue;
    }
    let m;
    if ((m = t.match(/^(#{1,4})\s+(.*)$/))) { closeList(); out.push(`<h${m[1].length + 1}>${inline(m[2])}</h${m[1].length + 1}>`); continue; }
    if (t.startsWith("|") && i + 1 < lines.length && /^\|[\s:|-]+\|$/.test(lines[i + 1].trim())) {
      closeList();
      const head = cells(t);
      const rows = [];
      for (i += 2; i < lines.length && lines[i].trim().startsWith("|"); i++) rows.push(cells(lines[i]));
      i--;
      const th = head.every((h) => h === "") ? "" : `<thead><tr>${head.map((h) => `<th>${inline(h)}</th>`).join("")}</tr></thead>`;
      out.push(`<div class="table-scroll"><table class="grid-table">${th}<tbody>${rows.map((r) =>
        `<tr>${r.map((c) => `<td>${inline(c)}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`);
      continue;
    }
    if ((m = line.match(/^(\s*)(?:[-*]|\d+\.)\s+(.*)$/))) {
      const type = /^\s*\d+\./.test(line) ? "ol" : "ul";
      if (m[1].length > 0 && list) { out.push(`<li class="sub">${inline(m[2])}</li>`); continue; }
      if (list !== type) { closeList(); out.push(`<${type}>`); list = type; }
      out.push(`<li>${inline(m[2])}</li>`);
      continue;
    }
    if (t.startsWith(">")) { closeList(); out.push(`<blockquote>${inline(t.replace(/^>\s?/, ""))}</blockquote>`); continue; }
    if (t === "") { closeList(); continue; }
    closeList();
    out.push(`<p>${inline(t)}</p>`);
  }
  closeList();
  return out.join("\n");
}

$("mdToggle").addEventListener("click", () => { state.mdSource = !state.mdSource; renderResult(state.result); });

// ---------- Langkah 4: validasi build ----------
const features = {
  ai: { available: true },
  validation: { available: false, reason: "Memeriksa…", maxAttempts: 3 },
  run: { available: false, ttlMinutes: 15 },
};

async function loadFeatures() {
  try { Object.assign(features, await api("/api/features")); } catch { features.validation.reason = "Server tidak merespons"; }
  $("aiUnavailable").hidden = features.ai.available;
  $("generateBtn").disabled = !features.ai.available;
  const v = features.validation;
  $("maxAttempts").textContent = v.maxAttempts;
  $("validateUnavailable").hidden = v.available;
  $("validateUnavailable").textContent = v.available ? "" : `Validasi build tidak tersedia: ${v.reason}`;
  $("validateBtn").disabled = !v.available;
  $("runOptLabel").hidden = !features.run.available;
  if (!features.run.available) $("runApp").checked = false;
  syncValidateLabel();
}

function syncValidateLabel() {
  if ($("validateBtn").querySelector(".spinner")) return; // sedang berjalan
  $("validateBtn").textContent = $("runApp").checked ? "Uji build & jalankan" : "Uji docker build";
}
$("runApp").addEventListener("change", syncValidateLabel);

// ---------- hasil uji jalan ----------
let runTimer = null;
let currentRun = null;

function clearRun() {
  clearInterval(runTimer);
  runTimer = null;
  $("runResult").innerHTML = "";
}

async function stopRun(name, silent) {
  try { await fetch(`/api/runs/${encodeURIComponent(name)}`, { method: "DELETE" }); } catch {}
  if (currentRun && currentRun.container === name) currentRun = null;
  if (!silent) {
    clearInterval(runTimer);
    $("runResult").innerHTML = `<div class="alert">Container <code>${esc(name)}</code> sudah dihentikan dan dihapus.</div>`;
  }
}

function serviceList(r) {
  if (r.mode !== "compose" || !r.services || !r.services.length) return "";
  return `<table class="grid-table svc-table"><thead><tr><th>Service</th><th>Status</th><th>Alamat</th></tr></thead><tbody>${
    r.services.map((s) => `<tr>
      <td><code>${esc(s.name)}</code><br><small class="muted">${esc(s.dockerfile)}${s.port ? ` · port ${esc(s.port)}` : ""}</small></td>
      <td>${s.ok ? `<span class="ok">✓ HTTP ${s.httpStatus}</span>` : `<span class="fail">✗</span> <small>${esc(s.error || "")}</small>`}</td>
      <td>${s.url && r.ok ? `<a class="svc" href="${esc(s.url)}" target="_blank" rel="noopener">${esc(s.url)} ↗</a>` : "–"}</td>
    </tr>`).join("")}</tbody></table>`;
}

function renderRun(r) {
  clearRun();
  const notes = (r.notes || []).map((n) => `<li>${esc(n)}</li>`).join("");
  const how = r.mode === "compose" ? "docker compose" : "docker run";
  if (!r.ok) {
    $("runResult").innerHTML = `<div class="runbox fail">
        <div class="runhead"><span class="dot fail"></span><strong>Aplikasi gagal berjalan</strong>
          <span class="muted">${how} · <code>${esc(r.dockerfile)}</code>${r.port ? ` · port ${esc(r.port)}` : ""}</span></div>
        <p>${esc(r.error)}</p>
        ${serviceList(r)}
        ${notes ? `<ul class="runnotes">${notes}</ul>` : ""}
        ${r.logs ? `<details open><summary>Log aplikasi (40 baris terakhir)</summary><pre>${esc(r.logs)}</pre></details>` : ""}
      </div>`;
    return;
  }
  currentRun = r;
  const warn = r.httpStatus >= 500 || !!r.assetError;
  $("runResult").innerHTML = `<div class="runbox ${warn ? "warn" : "ok"}">
      <div class="runhead"><span class="dot live"></span><strong>${r.assetError ? "Aplikasi hidup, tetapi tampilan rusak" : "Aplikasi hidup"}</strong>
        <span class="muted">merespons <b>HTTP ${r.httpStatus}</b>${r.redirect ? ` (dialihkan ${esc(r.redirect)})` : ""}${r.endpoint ? ` · endpoint <code>${esc(r.endpoint)}</code>` : ""} dalam ${r.seconds.toFixed(1)} dtk · ${how} · <code>${esc(r.dockerfile)}</code> · port ${esc(r.port)}</span></div>
      <div class="row wrap-row">
        ${r.url ? `<a class="btn" href="${esc(r.url)}" target="_blank" rel="noopener">Buka aplikasi ↗</a>
                   <code class="url">${esc(r.url)}</code>` : ""}
        <button type="button" class="secondary" id="stopRunBtn">Hentikan</button>
      </div>
      ${serviceList(r)}
      ${notes ? `<ul class="runnotes">${notes}</ul>` : ""}
      ${r.assetError && r.logs ? `<details><summary>Aset yang gagal dimuat</summary><pre>${esc(r.logs)}</pre></details>` : ""}
      <p class="muted small" id="runTtl"></p>
    </div>`;
  $("stopRunBtn").addEventListener("click", () => stopRun(r.container));
  // Selalu buka di tab baru (beberapa browser/embed mengabaikan target=_blank).
  $("runResult").querySelectorAll("a.btn, a.svc").forEach((a) => a.addEventListener("click", (ev) => {
    ev.preventDefault();
    // Catatan: opsi "noopener" membuat window.open selalu mengembalikan null, jadi opener diputus manual.
    const w = window.open(a.href, "_blank");
    if (w) w.opener = null;
  }));
  const tick = () => {
    const left = Math.max(0, Math.floor((r.expiresAt - Date.now()) / 1000));
    const el = $("runTtl");
    if (!el) return clearInterval(runTimer);
    if (left === 0) {
      clearInterval(runTimer);
      currentRun = null;
      $("runResult").innerHTML = `<div class="alert">Container demo sudah dihapus otomatis (batas waktu habis).</div>`;
      return;
    }
    el.textContent = `Container dihapus otomatis dalam ${Math.floor(left / 60)}:${String(left % 60).padStart(2, "0")} · nama ${r.container}`;
  };
  tick();
  runTimer = setInterval(tick, 1000);
}

function resetValidation() {
  if (currentRun) stopRun(currentRun.container, true); // jangan biarkan container lama menggantung
  clearRun();
  $("buildList").innerHTML = "";
  $("validateResult").innerHTML = "";
  $("buildLog").textContent = "";
  $("logBox").hidden = true;
  $("validateBadge").hidden = true;
}

const MAX_LOG_LINES = 3000;
let logLines = [];
function appendLog(line) {
  logLines.push(line);
  if (logLines.length > MAX_LOG_LINES) logLines = logLines.slice(-MAX_LOG_LINES);
  const pre = $("buildLog");
  const atBottom = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 30;
  pre.textContent = logLines.join("\n");
  if (atBottom) pre.scrollTop = pre.scrollHeight;
}

function addBuild(attempt, b) {
  const li = document.createElement("li");
  li.innerHTML = `<span class="${b.ok ? "ok" : "fail"}">${b.ok ? "✓ Berhasil" : "✗ Gagal"}</span>
    <span>Percobaan ${attempt} · <code>${esc(b.dockerfile)}</code>${b.netRetried ? ' <span class="muted">(diulang setelah gangguan jaringan)</span>' : ""}</span>
    <span class="muted">${b.seconds.toFixed(0)} dtk${b.imageSize ? " · image " + esc(b.imageSize) : ""}</span>
    ${b.error ? `<span class="err">${esc(b.error)}</span>` : ""}`;
  $("buildList").appendChild(li);
}

// Validasi yang sedang berjalan: AbortController untuk tombol Batalkan + tahap terakhir (untuk dialog).
let validation = null;

// Tutup tab/refresh saat validasi berjalan juga membatalkannya: minta konfirmasi browser.
window.addEventListener("beforeunload", (e) => {
  if (validation && !validation.cancelled) { e.preventDefault(); e.returnValue = ""; }
});

$("cancelBtn").addEventListener("click", () => {
  if (!validation) return;
  const dlg = $("cancelDialog");
  $("cancelStage").textContent = validation.stage || "memulai";
  // Tombol "Ya, batalkan" baru aktif sesaat setelah dialog muncul, agar klik ganda / Enter
  // yang terlanjur ditekan tidak langsung membatalkan.
  const yes = $("cancelYes");
  yes.disabled = true;
  clearTimeout(validation.armTimer);
  validation.armTimer = setTimeout(() => (yes.disabled = false), 700);
  dlg.showModal();
  $("cancelNo").focus();
});
$("cancelNo").addEventListener("click", () => $("cancelDialog").close());
$("cancelYes").addEventListener("click", () => {
  $("cancelDialog").close();
  if (!validation || validation.cancelled) return;
  validation.cancelled = true;
  busy($("cancelBtn"), true, "Membatalkan…");
  validation.controller.abort();
});

$("validateBtn").addEventListener("click", async () => {
  if (!state.analysis || !state.result || validation) return;
  const btn = $("validateBtn");
  resetValidation();
  logLines = [];
  $("logBox").hidden = false;
  $("logBox").open = true;
  busy(btn, true, "Memvalidasi…");
  const status = liveStatus($("validateStatus"));
  status.set("Memulai validasi…");
  validation = { controller: new AbortController(), stage: "memulai validasi", cancelled: false };
  const cancelBtn = $("cancelBtn");
  cancelBtn.hidden = false;
  busy(cancelBtn, false);
  let lastAttempt = 1;
  let lastStatusLogged = "";
  let lastRun = null;

  const handle = (e) => {
    switch (e.type) {
      case "status":
        status.set(e.message, e.detail || "");
        if (e.message) validation.stage = e.message.replace(/[…:]+$/, "");
        // Status berulang (mis. "Menunggu aplikasi merespons…" tiap 3 dtk) cukup di panel status, tidak di log.
        if (e.message && e.message !== lastStatusLogged) appendLog(`>>> ${e.message}`);
        lastStatusLogged = e.message || lastStatusLogged;
        break;
      case "log": appendLog(e.line); break;
      case "build": lastAttempt = e.attempt; addBuild(e.attempt, e.build); break;
      case "run": lastRun = e.run; renderRun(e.run); break;
      case "files":
        state.result.files = e.files;
        state.result.notes = (e.notes ? `[Perbaikan AI, percobaan ${e.attempt}] ${e.notes}\n\n` : "") + (state.result.notes || "");
        state.active = Math.max(0, state.result.files.findIndex((f) => f.path.endsWith("Dockerfile")));
        renderResult(state.result);
        appendLog(`>>> ${e.message}`);
        break;
      case "docs": {
        // Dokumentasi hasil validasi: tambahkan (atau ganti) di daftar file lalu tampilkan.
        const doc = e.files[0];
        const files = state.result.files.filter((f) => f.path !== doc.path);
        files.push(doc);
        state.result.files = files;
        state.active = files.length - 1;
        state.mdSource = false;
        renderResult(state.result);
        appendLog(`>>> ${e.message}`);
        break;
      }
      case "done": {
        const fixed = e.ok && e.attempt > 1;
        $("validateResult").innerHTML = `<div class="alert ${e.ok ? "ok" : "error"}">${esc(e.message)}${fixed
          ? " File di atas sudah diperbarui dengan versi hasil perbaikan AI." : ""}</div>`;
        const badge = $("validateBadge");
        badge.hidden = false;
        const runFailed = e.ok && lastRun && !lastRun.ok;
        badge.className = `badge ${e.ok && !runFailed ? "ok" : "fail"}`;
        badge.textContent = e.ok ? (fixed ? `build lolos (percobaan ${e.attempt})` : "build lolos") : "build gagal";
        if (e.ok && currentRun) badge.textContent += currentRun.assetError ? " · tampilan rusak" : " · aplikasi hidup";
        if (e.ok && currentRun && currentRun.assetError) badge.className = "badge fail";
        if (runFailed) badge.textContent += " · aplikasi gagal jalan";
        if (e.ok) $("logBox").open = false;
        break;
      }
      case "error":
        $("validateResult").innerHTML = `<div class="alert error">${esc(e.message)}</div>`;
        break;
    }
  };

  try {
    const res = await fetch("/api/validate", {
      method: "POST",
      signal: validation.controller.signal,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        analysis: state.analysis, files: state.result.files, autoFix: $("autoFix").checked, run: $("runApp").checked,
      }),
    });
    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    const reader = res.body.getReader();
    const dec = new TextDecoder();
    let buf = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      let i;
      while ((i = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, i).trim();
        buf = buf.slice(i + 1);
        if (line) handle(JSON.parse(line));
      }
    }
  } catch (err) {
    if (validation.cancelled) {
      appendLog(">>> Validasi dibatalkan oleh pengguna");
      $("validateResult").innerHTML = `<div class="alert warn">Validasi dibatalkan pada tahap
        <strong>${esc(validation.stage)}</strong>. Prosesnya dihentikan; image dan container demonya dihapus oleh server.
        Klik <strong>Uji build &amp; jalankan</strong> untuk mengulang.</div>`;
      const badge = $("validateBadge");
      badge.hidden = false;
      badge.className = "badge";
      badge.textContent = "dibatalkan";
    } else {
      $("validateResult").innerHTML = `<div class="alert error">${esc(err.message)}</div>`;
    }
  } finally {
    status.stop();
    busy(btn, false);
    clearTimeout(validation.armTimer);
    if ($("cancelDialog").open) $("cancelDialog").close(); // validasi selesai saat dialog masih terbuka
    busy(cancelBtn, false);
    cancelBtn.hidden = true;
    validation = null;
  }
});

$("copyBtn").addEventListener("click", async () => {
  const f = state.result.files[state.active];
  try { await navigator.clipboard.writeText(f.content); $("copyBtn").textContent = "Tersalin ✓"; }
  catch { $("copyBtn").textContent = "Gagal menyalin"; }
  setTimeout(() => ($("copyBtn").textContent = "Salin"), 1500);
});

function saveBlob(blob, name) {
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 1000);
}
$("dlBtn").addEventListener("click", () => {
  const f = state.result.files[state.active];
  saveBlob(new Blob([f.content], { type: "text/plain" }), f.path.split("/").pop());
});
$("zipBtn").addEventListener("click", async () => {
  try {
    const blob = await api("/api/zip", { name: state.analysis.repo.name, files: state.result.files });
    saveBlob(blob, `${state.analysis.repo.name}-docker.zip`);
  } catch (err) { showErr($("generateErr"), err.message); }
});

loadFeatures();
