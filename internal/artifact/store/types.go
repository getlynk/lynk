package store

import (
	"mime"
	"path"
	"strings"
)

// What agents publish most and systems disagree on.
var types = map[string]string{
	".md": "text/markdown", ".markdown": "text/markdown", ".txt": "text/plain", ".log": "text/plain", ".csv": "text/csv", ".tsv": "text/tab-separated-values",
	".html": "text/html", ".htm": "text/html", ".css": "text/css", ".js": "text/javascript", ".mjs": "text/javascript", ".json": "application/json",
	".jsonl": "text/plain", ".map": "application/json", ".xml": "application/xml", ".yaml": "text/plain", ".yml": "text/plain", ".toml": "text/plain",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".avif": "image/avif", ".heic": "image/heic", ".ico": "image/x-icon", ".pdf": "application/pdf", ".wasm": "application/wasm",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".wav": "audio/wav",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".zip": "application/zip",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".diff": "text/plain", ".patch": "text/plain", ".sql": "text/plain", ".sh": "text/plain", ".py": "text/plain", ".go": "text/plain",
	".ts": "text/plain", ".tsx": "text/plain", ".jsx": "text/plain", ".rs": "text/plain", ".swift": "text/plain",
	".odt": "application/vnd.oasis.opendocument.text", ".ods": "application/vnd.oasis.opendocument.spreadsheet", ".odp": "application/vnd.oasis.opendocument.presentation",
	".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint", ".rtf": "application/rtf",
	".docm": "application/vnd.ms-word.document.macroEnabled.12", ".xlsm": "application/vnd.ms-excel.sheet.macroEnabled.12", ".pptm": "application/vnd.ms-powerpoint.presentation.macroEnabled.12",
	".xlsb": "application/vnd.ms-excel.sheet.binary.macroEnabled.12", ".epub": "application/epub+zip", ".ipynb": "application/x-ipynb+json",
	".sqlite": "application/vnd.sqlite3", ".sqlite3": "application/vnd.sqlite3", ".db": "application/vnd.sqlite3",
	".heif": "image/heif", ".tif": "image/tiff", ".tiff": "image/tiff", ".flac": "audio/flac", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".aac": "audio/aac",
	".mkv": "video/x-matroska", ".avi": "video/x-msvideo", ".m4v": "video/mp4", ".tar": "application/x-tar", ".tgz": "application/gzip", ".gz": "application/gzip",
	".ndjson": "text/plain", ".geojson": "application/json", ".mmd": "text/plain", ".mermaid": "text/plain", ".tex": "text/plain", ".ini": "text/plain", ".conf": "text/plain",
	".kt": "text/plain", ".java": "text/plain", ".rb": "text/plain", ".php": "text/plain", ".c": "text/plain", ".h": "text/plain", ".cc": "text/plain", ".cpp": "text/plain", ".cs": "text/plain",
	".vue": "text/plain", ".svelte": "text/plain", ".scss": "text/plain", ".lua": "text/plain", ".r": "text/plain", ".tf": "text/plain", ".dart": "text/plain", ".ex": "text/plain",
	".bash": "text/plain", ".zsh": "text/plain", ".ps1": "text/plain", ".graphql": "text/plain", ".proto": "text/plain", ".srt": "text/plain", ".vtt": "text/vtt", ".ics": "text/calendar",
}

// TypeOf guesses from the name alone. The bytes are never looked at, because what looks like a page in an upload should
// not become one.
func TypeOf(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t := types[ext]; t != "" {
		return t
	}
	if t, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil {
		return t
	}
	return "application/octet-stream"
}
