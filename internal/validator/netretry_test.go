package validator

import (
	"strings"
	"testing"
)

func TestNetFailure(t *testing.T) {
	pipTimeout := `#10 46.84 Downloading cryptography-51.0.1-cp311-abi3-manylinux_2_34_x86_64.whl (4.5 MB)
#10 77.10 ERROR: Exception:
#10 77.10 pip._vendor.urllib3.exceptions.ReadTimeoutError: HTTPSConnectionPool(host='files.pythonhosted.org', port=443): Read timed out.
ERROR: failed to solve: process "/bin/sh -c pip install -r requirements.txt" did not complete successfully: exit code: 2`
	npmReset := "npm ERR! code ECONNRESET\nnpm ERR! network aborted"
	registry := `ERROR: failed to solve: node:22-alpine: failed to resolve source metadata for docker.io/library/node:22-alpine: failed to do request: Head "https://registry-1.docker.io/v2/library/node/manifests/22-alpine": dial tcp: lookup registry-1.docker.io: no such host`
	apt := "E: Failed to fetch http://deb.debian.org/debian/pool/main/g/gcc/gcc_12.deb  Temporary failure resolving 'deb.debian.org'"

	notNet := map[string]string{
		"syntax":   "/bin/sh: 1: Syntax error: unexpected EOF\nERROR: failed to solve: process \"/bin/sh -c ...\" did not complete successfully: exit code: 2",
		"maven":    "[ERROR] Failed to execute goal on project api: Could not resolve dependencies for project x:api:jar:1.0",
		"pipBuild": "error: subprocess-exited-with-error\n× Building wheel for multidict (pyproject.toml) did not run successfully.",
		// Peringatan retry pip di awal, kegagalan akhirnya karena hal lain.
		"retryThenOther": "WARNING: Retrying (Retry(total=4, connect=None, read=None, redirect=None, status=None)) after connection broken by 'ReadTimeoutError(...)'\n" +
			"ERROR: Could not find a version that satisfies the requirement foo==9.9",
	}
	for name, log := range map[string]string{"pip": pipTimeout, "npm": npmReset, "registry": registry, "apt": apt} {
		if netFailure(BuildResult{LogTail: log}) == "" {
			t.Errorf("%s: gangguan jaringan tidak terdeteksi", name)
		}
	}
	for name, log := range notNet {
		if got := netFailure(BuildResult{LogTail: log}); got != "" {
			t.Errorf("%s: bukan gangguan jaringan, tapi terdeteksi: %s", name, got)
		}
	}
	if netFailure(BuildResult{OK: true, LogTail: pipTimeout}) != "" {
		t.Error("build sukses tidak boleh diulang")
	}
	if netFailure(BuildResult{Error: "build melebihi batas waktu 10m0s", LogTail: pipTimeout}) != "" {
		t.Error("BUILD_TIMEOUT tidak boleh diulang")
	}
	// Hanya bagian akhir log yang diperiksa.
	old := "npm ERR! code ECONNRESET\n" + strings.Repeat("step ok\n", 60) + "error TS2345: Argument of type"
	if got := netFailure(BuildResult{LogTail: old}); got != "" {
		t.Errorf("error jaringan jauh di awal log tidak boleh dihitung: %s", got)
	}
}
