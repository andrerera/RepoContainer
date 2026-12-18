package validator

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// RepoContainer memanggil Docker lewat docker.sock, jadi bind mount relatif di compose
// (mis. ./mongo-init.js:/docker-entrypoint-initdb.d/init.js) di-resolve oleh daemon di
// HOST, tempat folder sumber sementara tidak ada: Docker membuat folder kosong dan
// service gagal ("EISDIR: illegal operation on a directory"). Untuk uji jalan, file
// tersebut "dipanggang" ke image turunan (FROM <image> + COPY) yang build context-nya
// dikirim lewat API, sehingga hasilnya sama dengan bind mount di komputer pengguna.

type volItem struct {
	src, dst, mode string
}

func (v volItem) bind() bool {
	return strings.HasPrefix(v.src, ".") || strings.HasPrefix(v.src, "/") || strings.HasPrefix(v.src, "~")
}

func (v volItem) relative() bool { return strings.HasPrefix(v.src, ".") }

func (v volItem) short() string {
	s := v.dst
	if v.src != "" {
		s = v.src + ":" + v.dst
	}
	if v.mode != "" {
		s += ":" + v.mode
	}
	return s
}

// serviceVolumes membaca daftar "volumes:" sebuah blok service (sintaks pendek dan panjang).
func serviceVolumes(block string) []volItem {
	var out []volItem
	vi := -1      // indent baris "volumes:"
	var cur *volItem // item sintaks panjang yang sedang dibaca
	itemIndent := -1
	flush := func() {
		if cur != nil && cur.dst != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, l := range strings.Split(strings.ReplaceAll(block, "\r\n", "\n"), "\n") {
		ind, k, val := yamlLine(l)
		if k == "" && val == "" {
			continue
		}
		if vi < 0 {
			if k == "volumes" && val == "" {
				vi = ind
			}
			continue
		}
		if ind <= vi {
			break
		}
		if k == "" { // item daftar "- …"
			flush()
			itemIndent = ind
			if lk, lv, ok := strings.Cut(val, ":"); ok && isLongVolKey(strings.TrimSpace(lk)) && !strings.Contains(lv, "/") {
				cur = &volItem{}
				setLongVol(cur, strings.TrimSpace(lk), strings.Trim(strings.TrimSpace(lv), `"'`))
				continue
			}
			if lk, lv, ok := strings.Cut(val, ": "); ok && isLongVolKey(lk) { // "- source: ./x"
				cur = &volItem{}
				setLongVol(cur, lk, strings.Trim(strings.TrimSpace(lv), `"'`))
				continue
			}
			parts := strings.Split(strings.Trim(val, `"'`), ":")
			switch len(parts) {
			case 1:
				out = append(out, volItem{dst: parts[0]})
			case 2:
				out = append(out, volItem{src: parts[0], dst: parts[1]})
			default:
				out = append(out, volItem{src: parts[0], dst: parts[1], mode: parts[2]})
			}
			continue
		}
		if cur != nil && ind > itemIndent {
			setLongVol(cur, k, val)
		}
	}
	flush()
	return out
}

func isLongVolKey(k string) bool {
	return k == "type" || k == "source" || k == "target" || k == "read_only"
}

func setLongVol(v *volItem, k, val string) {
	switch k {
	case "source":
		v.src = val
	case "target":
		v.dst = val
	case "read_only":
		if val == "true" {
			v.mode = "ro"
		}
	}
}

var tagUnsafeRe = regexp.MustCompile(`[^a-z0-9_.-]+`)

// bakeMounts membuat image turunan untuk service pendukung (yang tidak di-build) yang
// mem-bind-mount file dari repositori. Hasil: service → override (image + volume yang
// tersisa). Service yang gagal dipanggang dibiarkan seperti aslinya.
func (v *Validator) bakeMounts(ctx context.Context, src, project string, plan *composePlan, emit func(Event)) (map[string]bakedSvc, []string) {
	baked := map[string]bakedSvc{}
	var images []string
	projDir := filepath.Join(src, filepath.FromSlash(path.Dir(plan.file)))
	for _, s := range plan.services {
		if s.Build || serviceMountsDockerSock(plan.content, s.Name) {
			continue
		}
		block := serviceBlock(plan.content, s.Name)
		m := composeImageRe.FindStringSubmatch(block)
		if m == nil {
			continue
		}
		vols := serviceVolumes(block)
		var keep []string
		var docker strings.Builder
		fmt.Fprintf(&docker, "FROM %s\n", m[1])
		safe := tagUnsafeRe.ReplaceAllString(strings.ToLower(s.Name), "-")
		ctxDir := filepath.Join(src, ".rc-run.bake", safe)
		n := 0
		for _, vol := range vols {
			if !vol.bind() || !vol.relative() {
				keep = append(keep, vol.short())
				continue
			}
			from := filepath.Join(projDir, filepath.FromSlash(path.Clean(vol.src)))
			if !strings.HasPrefix(from, src) {
				keep = append(keep, vol.short())
				continue
			}
			fi, err := os.Stat(from)
			if err != nil {
				continue // sumber tidak ada: di host pun Docker hanya membuat folder kosong
			}
			name := fmt.Sprintf("m%d", n)
			if err := copyPath(from, filepath.Join(ctxDir, name)); err != nil {
				keep = append(keep, vol.short())
				continue
			}
			if fi.IsDir() {
				fmt.Fprintf(&docker, "COPY %s/ %s/\n", name, strings.TrimSuffix(vol.dst, "/"))
			} else {
				fmt.Fprintf(&docker, "COPY %s %s\n", name, vol.dst)
			}
			n++
		}
		if n == 0 {
			os.RemoveAll(ctxDir)
			continue
		}
		tag := project + "-" + safe + "-files"
		emit(Event{Type: "status", Message: "Menyiapkan file untuk service " + s.Name + "…",
			Detail: "bind mount dari repositori disalin ke image sementara (uji jalan memakai Docker host)"})
		bctx, cancel := context.WithTimeout(ctx, v.cfg.BuildTimeout)
		cmd := exec.CommandContext(bctx, "docker", "build", "-q", "-t", tag, "-f", "-", ctxDir)
		cmd.Stdin = strings.NewReader(docker.String())
		cmd.Env = cleanCmdEnv(nil)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			emit(Event{Type: "log", Line: "[compose] gagal menyiapkan file service " + s.Name + ": " + lastLines(string(out), 5)})
			continue
		}
		images = append(images, tag)
		baked[s.Name] = bakedSvc{image: tag, keep: keep}
	}
	return baked, images
}

type bakedSvc struct {
	image string
	keep  []string // volume yang tetap dipasang (named volume, path absolut)
}

// copyPath menyalin file atau folder (rekursif, tanpa symlink keluar folder).
func copyPath(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if fi.IsDir() {
		if err := os.MkdirAll(to, 0o755); err != nil {
			return err
		}
		entries, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPath(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()|0o444)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, " | ")
}
