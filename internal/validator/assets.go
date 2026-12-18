package validator

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Halaman yang membalas 200 belum tentu tampil benar: jika CSS/JS/gambar yang dirujuk HTML
// gagal dimuat (mis. build memakai basePath "/repo" tetapi file disajikan di root), pengguna
// melihat halaman polos. checkAssets memuat halaman, mengikuti redirect di host yang sama,
// lalu mencoba aset yang dirujuknya.

const (
	maxAssetChecks = 15
	maxPageBytes   = 2 << 20
)

var (
	assetTagRe  = regexp.MustCompile(`(?is)<(link|script|img)\b([^>]*)>`)
	assetAttrRe = regexp.MustCompile(`(?is)\b(href|src|rel|as)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
)

type assetRef struct {
	url  string
	kind string // css | js | img
}

// assetRefs mengambil aset yang dibutuhkan halaman: stylesheet, script, gambar, ikon,
// dan preload/modulepreload. Link navigasi (<a>, <link rel=canonical>) diabaikan.
func assetRefs(html string) []assetRef {
	var out []assetRef
	for _, m := range assetTagRe.FindAllStringSubmatch(html, -1) {
		tag := strings.ToLower(m[1])
		attrs := map[string]string{}
		for _, a := range assetAttrRe.FindAllStringSubmatch(m[2], -1) {
			attrs[strings.ToLower(a[1])] = a[2] + a[3] + a[4]
		}
		rel := strings.ToLower(attrs["rel"])
		var ref, kind string
		switch tag {
		case "script":
			ref, kind = attrs["src"], "js"
		case "img":
			ref, kind = attrs["src"], "img"
		case "link":
			ref = attrs["href"]
			switch {
			case strings.Contains(rel, "stylesheet"):
				kind = "css"
			case strings.Contains(rel, "modulepreload"):
				kind = "js"
			case strings.Contains(rel, "preload"):
				switch strings.ToLower(attrs["as"]) {
				case "style":
					kind = "css"
				case "script":
					kind = "js"
				case "image":
					kind = "img"
				}
			case strings.Contains(rel, "icon"):
				kind = "img"
			}
		}
		ref = strings.TrimSpace(ref)
		if ref == "" || kind == "" || strings.HasPrefix(ref, "data:") || strings.HasPrefix(ref, "blob:") || strings.HasPrefix(ref, "#") {
			continue
		}
		out = append(out, assetRef{url: ref, kind: kind})
	}
	return out
}

// pickAssets memilih aset yang dicek: hanya di host yang sama, CSS dulu lalu JS lalu gambar.
func pickAssets(page *url.URL, refs []assetRef) []assetRef {
	seen := map[string]bool{}
	var css, js, img []assetRef
	for _, r := range refs {
		u, err := page.Parse(r.url)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != page.Host {
			continue // CDN / domain lain bukan tanggung jawab image ini
		}
		u.Fragment = ""
		s := u.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		r.url = s
		switch r.kind {
		case "css":
			css = append(css, r)
		case "js":
			js = append(js, r)
		default:
			img = append(img, r)
		}
	}
	all := append(append(css, js...), img...)
	if len(all) > maxAssetChecks {
		all = all[:maxAssetChecks]
	}
	return all
}

type assetReport struct {
	page    string   // path halaman yang diperiksa (setelah redirect)
	status  int      // status HTTP halaman itu (setelah redirect)
	checked int      // jumlah aset yang dicoba
	broken  []string // "404 /path" untuk aset yang gagal
	// redirect: redirect absolut ke host/port lain ("/ → http://localhost/repo/"); kosong jika aman.
	redirect string
}

// checkAssets memuat target (mengikuti redirect di host yang sama) dan mencoba aset-asetnya.
func checkAssets(ctx context.Context, target string) (assetReport, error) {
	var rep assetReport
	base, err := url.Parse(target)
	if err != nil {
		return rep, err
	}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || (req.URL.Host != base.Host && req.URL.Hostname() != base.Hostname() &&
				req.URL.Hostname() != "localhost" && req.URL.Hostname() != "127.0.0.1") {
				return http.ErrUseLastResponse
			}
			if req.URL.Host != base.Host {
				// Redirect absolut yang menyebut port internal (mis. nginx "http://localhost/repo/") tidak
				// bisa dibuka dari port yang dipublikasikan: browser pengguna akan lari ke port 80.
				if rep.redirect == "" {
					rep.redirect = via[len(via)-1].URL.RequestURI() + " → " + req.URL.String()
				}
				req.URL.Host = base.Host
				req.Host = base.Host
			}
			return nil
		},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	resp, err := client.Do(req)
	if err != nil {
		return rep, err
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	resp.Body.Close()
	page := resp.Request.URL
	rep.page = page.RequestURI()
	rep.status = resp.StatusCode
	if resp.StatusCode >= 400 {
		return rep, nil // halaman error: asetnya tidak relevan
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		return rep, nil
	}
	for _, a := range pickAssets(page, assetRefs(string(data))) {
		rep.checked++
		status, ctype, err := fetchAsset(ctx, client, a.url)
		u, _ := url.Parse(a.url)
		where := a.url
		if u != nil {
			where = u.RequestURI()
		}
		switch {
		case err != nil:
			rep.broken = append(rep.broken, "error "+where+" ("+err.Error()+")")
		case status >= 400:
			rep.broken = append(rep.broken, fmt.Sprintf("%d %s", status, where))
		case (a.kind == "css" || a.kind == "js") && strings.Contains(ctype, "text/html"):
			// Fallback SPA (try_files … /index.html) membalas HTML 200 untuk file yang tidak ada;
			// browser menolaknya sebagai CSS/JS, jadi tampilan tetap rusak.
			rep.broken = append(rep.broken, fmt.Sprintf("%d %s (berisi HTML, bukan %s: file tidak ada, dijawab fallback index.html)",
				status, where, strings.ToUpper(a.kind)))
		}
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
	}
	return rep, nil
}

func fetchStatus(ctx context.Context, client *http.Client, u string) (int, error) {
	st, _, err := fetchAsset(ctx, client, u)
	return st, err
}

// fetchAsset: status dan Content-Type (huruf kecil) sebuah URL.
func fetchAsset(ctx context.Context, client *http.Client, u string) (int, string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	return resp.StatusCode, strings.ToLower(resp.Header.Get("Content-Type")), nil
}

// failure menyusun pesan & log untuk AI/pengguna; kosong jika semua aset termuat.
func (r assetReport) failure(basePath string) (msg, logs string) {
	if len(r.broken) == 0 && r.redirect != "" {
		msg = "Halaman memakai redirect absolut yang membuang port publik (" + r.redirect + "): dibuka dari " +
			"port yang dipetakan, browser akan pindah ke port lain dan gagal."
		logs = "Redirect: " + r.redirect + "\nGunakan redirect relatif. Untuk nginx tambahkan \"absolute_redirect off;\" " +
			"di blok server (atau return 302 dengan path relatif yang tidak diubah menjadi URL absolut).\n"
		return msg, logs
	}
	if len(r.broken) == 0 {
		return "", ""
	}
	msg = fmt.Sprintf("Halaman %s berhasil dimuat, tetapi %d dari %d aset (CSS/JS/gambar) gagal dimuat, jadi tampilan aplikasi rusak.",
		r.page, len(r.broken), r.checked)
	var b strings.Builder
	fmt.Fprintf(&b, "Aset yang gagal dimuat dari halaman %s:\n", r.page)
	for _, x := range r.broken {
		b.WriteString("  " + x + "\n")
	}
	if p := commonPrefix(r.broken); p != "" {
		fmt.Fprintf(&b, "Semua URL yang gagal berawalan %s.", p)
		if basePath != "" && strings.HasPrefix(p, basePath) {
			fmt.Fprintf(&b, " Ini basePath dari konfigurasi build (%s): file hasil build harus disajikan di bawah path itu.", basePath)
		}
		b.WriteString("\n")
	}
	return msg, b.String()
}

// commonPrefix: segmen path pertama yang sama pada semua URL gagal (mis. "/repo/"), atau "".
func commonPrefix(broken []string) string {
	prefix := ""
	for i, x := range broken {
		_, p, _ := strings.Cut(x, " ")
		p = strings.SplitN(p, " ", 2)[0]
		seg := ""
		if parts := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2); len(parts) == 2 && parts[0] != "" && parts[0] != "_next" &&
			parts[0] != "assets" && parts[0] != "static" {
			seg = "/" + parts[0] + "/"
		}
		if i == 0 {
			prefix = seg
		} else if seg != prefix {
			return ""
		}
	}
	return prefix
}
