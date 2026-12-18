package analyzer

import (
	"path"
	"strings"
)

// langInfo memetakan ekstensi ke nama bahasa & apakah termasuk bahasa pemrograman
// (markup/data seperti Markdown/JSON tidak dipakai untuk menentukan bahasa utama).
type langInfo struct {
	Name        string
	Programming bool
}

var extLang = map[string]langInfo{
	".go": {"Go", true}, ".py": {"Python", true}, ".js": {"JavaScript", true}, ".mjs": {"JavaScript", true},
	".cjs": {"JavaScript", true}, ".jsx": {"JavaScript", true}, ".ts": {"TypeScript", true}, ".tsx": {"TypeScript", true},
	".java": {"Java", true}, ".kt": {"Kotlin", true}, ".kts": {"Kotlin", true}, ".scala": {"Scala", true},
	".php": {"PHP", true}, ".rb": {"Ruby", true}, ".rs": {"Rust", true}, ".cs": {"C#", true}, ".fs": {"F#", true},
	".c": {"C", true}, ".h": {"C", true}, ".cpp": {"C++", true}, ".cc": {"C++", true}, ".hpp": {"C++", true},
	".swift": {"Swift", true}, ".dart": {"Dart", true}, ".ex": {"Elixir", true}, ".exs": {"Elixir", true},
	".vue": {"Vue", true}, ".svelte": {"Svelte", true}, ".sh": {"Shell", true}, ".lua": {"Lua", true},
	".r": {"R", true}, ".pl": {"Perl", true}, ".clj": {"Clojure", true}, ".hs": {"Haskell", true},
	".html": {"HTML", false}, ".htm": {"HTML", false}, ".css": {"CSS", false}, ".scss": {"SCSS", false},
	".sass": {"SCSS", false}, ".less": {"Less", false}, ".md": {"Markdown", false}, ".json": {"JSON", false},
	".yml": {"YAML", false}, ".yaml": {"YAML", false}, ".toml": {"TOML", false}, ".xml": {"XML", false},
	".sql": {"SQL", false}, ".ipynb": {"Jupyter Notebook", false}, ".blade.php": {"Blade", false},
}

// ignoredDirs adalah folder yang tidak dihitung (dependency/hasil build).
var ignoredDirs = map[string]bool{
	"node_modules": true, "vendor": true, ".git": true, "dist": true, "build": true, "target": true,
	"__pycache__": true, ".venv": true, "venv": true, "env": true, ".next": true, ".nuxt": true,
	"coverage": true, ".idea": true, ".vscode": true, "bin": true, "obj": true, ".gradle": true,
	"third_party": true, "out": true, ".dart_tool": true, "Pods": true,
}

// runtimeOfLang memetakan bahasa ke "runtime" yang dipakai generator.
var runtimeOfLang = map[string]string{
	"JavaScript": "node", "TypeScript": "node", "Vue": "node", "Svelte": "node",
	"Python": "python", "Jupyter Notebook": "python", "Go": "go", "Java": "java", "Kotlin": "java",
	"Scala": "java", "PHP": "php", "Ruby": "ruby", "Rust": "rust", "C#": "dotnet", "F#": "dotnet",
}

func isIgnored(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if ignoredDirs[seg] {
			return true
		}
	}
	return false
}

func langOf(p string) (langInfo, bool) {
	lower := strings.ToLower(p)
	if strings.HasSuffix(lower, ".blade.php") {
		return extLang[".blade.php"], true
	}
	if strings.HasSuffix(lower, ".min.js") || strings.HasSuffix(lower, ".min.css") {
		return langInfo{}, false
	}
	li, ok := extLang[path.Ext(lower)]
	return li, ok
}
