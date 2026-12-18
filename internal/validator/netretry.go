package validator

import (
	"regexp"
	"strings"
)

// Build yang gagal karena gangguan jaringan (unduhan dari PyPI/npm/registry timeout atau
// terputus) bukan kesalahan konfigurasi: mengirimnya ke AI hanya membuang satu jatah perbaikan,
// dan AI cenderung "memperbaiki" hal yang tidak rusak. Build seperti ini cukup diulang; layer
// yang sudah selesai diambil dari cache sehingga pengulangan cepat.

// Pola sengaja sempit: "unexpected EOF" (bisa error sintaks shell) atau "Could not resolve
// dependencies" (Maven, artefak memang tidak ada) bukan gangguan jaringan.
var netErrorRe = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`ReadTimeoutError`, `ConnectTimeoutError`, `Read timed out`, `Connection timed out`,
	`connection reset by peer`, `Connection aborted`, `Connection broken`, `IncompleteRead`,
	`\bETIMEDOUT\b`, `\bECONNRESET\b`, `\bECONNREFUSED\b`, `\bEAI_AGAIN\b`, `ERR_SOCKET_TIMEOUT`,
	`ENOTFOUND registry`, `socket hang up`, `network timeout`,
	`Temporary failure in name resolution`, `Temporary failure resolving`, `Could not resolve host`, `no such host`,
	`TLS handshake timeout`, `i/o timeout`, `network is unreachable`,
	`429 Too Many Requests`, `\b50[234] (?:Bad Gateway|Service Unavailable|Gateway Time-?out)`,
	`failed to do request`,
}, "|"))

// netTailLines: hanya bagian akhir log yang diperiksa. Error jaringan jauh sebelum kegagalan
// akhir (mis. sudah diulang dan berhasil oleh package manager) tidak dihitung.
const netTailLines = 40

// netFailure mengembalikan baris log yang menunjukkan gangguan jaringan ("" jika bukan).
// Build yang melebihi BUILD_TIMEOUT tidak diulang: build itu memang terlalu lama.
func netFailure(res BuildResult) string {
	if res.OK || strings.Contains(res.Error, "batas waktu") {
		return ""
	}
	lines := strings.Split(strings.TrimRight(res.LogTail, "\n"), "\n")
	if len(lines) > netTailLines {
		lines = lines[len(lines)-netTailLines:]
	}
	for _, line := range lines {
		if strings.Contains(line, "Retrying (Retry(") {
			continue // pip masih mencoba ulang; bukan kegagalan akhirnya
		}
		if netErrorRe.MatchString(line) {
			line = strings.TrimSpace(line)
			if len(line) > 200 {
				line = line[:200] + "…"
			}
			return line
		}
	}
	return ""
}
