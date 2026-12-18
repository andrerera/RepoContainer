package analyzer

import (
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"

	"repocontainer/internal/repo"
)

// Pola alamat listen di kode Go: r.Run(":3333"), http.ListenAndServe("0.0.0.0:8081", h),
// app.Listen(":3000"), e.Start(":1323"), &http.Server{Addr: ":9000"}.
var goListenRe = regexp.MustCompile(`(?:\.(?:Run|RunTLS|ListenAndServe|ListenAndServeTLS|Listen|Start)\(\s*|Addr:\s*)"([\w.\-\[\]]*):(\d{2,5})"`)

// goListen mencari alamat listen pertama di kode Go. host kosong = semua interface.
func goListen(src string) (host string, port int, ok bool) {
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		m := goListenRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		p, err := strconv.Atoi(m[2])
		if err != nil || p <= 0 || p > 65535 {
			continue
		}
		return m[1], p, true
	}
	return "", 0, false
}

// applyCodePorts membaca main.go dari entrypoint Go dan menimpa port bawaan (8080)
// dengan port yang benar-benar dipakai kode. Jika aplikasi hanya listen di
// localhost, ditambahkan peringatan karena tidak bisa diakses dari luar container.
func applyCodePorts(ctx context.Context, c *repo.Client, r *repo.Repo, a *Analysis) {
	type key struct{ dir, entry string }
	cache := map[key]*Stack{}
	update := func(st *Stack) {
		if st.Runtime != "go" || st.Entrypoint == "" {
			return
		}
		k := key{st.AppDir, st.Entrypoint}
		if done, ok := cache[k]; ok {
			if done != nil {
				st.Port, st.Info["portFrom"] = done.Port, done.Info["portFrom"]
			}
			return
		}
		cache[k] = nil
		file := path.Join(st.AppDir, st.Entrypoint, "main.go")
		src, err := c.ReadFile(ctx, r, file, maxFileBytes)
		if err != nil {
			return
		}
		host, port, ok := goListen(src)
		if !ok {
			return
		}
		st.Port = port
		st.Info["portFrom"] = file
		delete(st.Info, "portGuess")
		st.Evidence = append(st.Evidence, "Port "+strconv.Itoa(port)+" dibaca dari "+file)
		if host == "localhost" || host == "127.0.0.1" || host == "[::1]" {
			a.Warnings = append(a.Warnings, file+" listen di "+host+":"+strconv.Itoa(port)+
				", jadi aplikasi tidak bisa diakses dari luar container. Ubah alamatnya menjadi \":"+strconv.Itoa(port)+"\" (semua interface).")
		}
		cache[k] = st
	}
	update(&a.Stack)
	for i := range a.Components {
		update(&a.Components[i])
	}
}
