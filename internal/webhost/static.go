package webhost

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// staticTypes pins the content type of the files a web bundle is made of.
// mime.TypeByExtension reads the Windows registry, where ".js" is often
// "text/plain", which browsers refuse for module scripts.
var staticTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".map":         "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json; charset=utf-8",
	".txt":         "text/plain; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".wasm":        "application/wasm",
}

// StaticHandler serves a single-page web bundle from fsys (an os.Root FS for
// --web-dir, or an embed.FS sub-tree):
//
//   - GET and HEAD only; regular files only, never a directory listing;
//   - a path that names no file and has no extension gets index.html (client
//     side routes); a missing file with an extension is a 404, so a broken
//     asset link is not answered with HTML;
//   - "/api" paths, dot files, Windows short names and paths that are not in
//     canonical form are never served, whatever the bundle contains;
//   - every answer forbids framing;
//   - index.html is revalidated on every load, files under assets/ (content
//     hashed by the bundler) are immutable, the rest is cached briefly.
//
// A nil fsys answers 404 everywhere: the API works without a bundle.
func StaticHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// The UI is never meant to be framed: a page that could frame it
		// could trick the owner into clicking through it.
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		name, ok := staticName(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad_path")
			return
		}
		if fsys == nil || reservedPath(name) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		if name != "" && serveStaticFile(w, r, fsys, name) {
			return
		}
		if path.Ext(name) != "" || !serveStaticFile(w, r, fsys, "index.html") {
			writeError(w, http.StatusNotFound, "not_found")
		}
	})
}

// staticName maps the request path to a slash-separated name inside the
// bundle ("" for the root). ok is false for anything that is not a plain
// canonical path: dot segments, empty segments, backslashes, NULs and encoded
// separators are rejected instead of being cleaned, so a traversal attempt
// never reaches the file system.
func staticName(r *http.Request) (string, bool) {
	p := r.URL.Path
	esc := strings.ToLower(r.URL.EscapedPath())
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00") ||
		strings.Contains(esc, "%2f") || strings.Contains(esc, "%5c") {
		return "", false
	}
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" {
		return "", true
	}
	if path.Clean(trimmed) != trimmed {
		return "", false
	}
	name := trimmed[1:]
	if !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// reservedPath reports the names that are never served, whatever the bundle
// holds: anything under "api", dot files, and the spellings a Windows file
// system resolves to some other name than the one written, which would walk
// around those two rules: 8.3 short names ("SECRET~1" for ".secret-file"),
// alternate data streams and drive prefixes ("x:y"), and trailing dots or
// spaces (NTFS ignores them: "api." is "api"). Names are compared case-folded
// because the file system may be case-insensitive.
func reservedPath(name string) bool {
	if name == "" {
		return false
	}
	segs := strings.Split(strings.ToLower(name), "/")
	if segs[0] == "api" {
		return true
	}
	for _, seg := range segs {
		if strings.HasPrefix(seg, ".") || strings.ContainsAny(seg, "~:") ||
			strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return true
		}
	}
	return false
}

// serveStaticFile serves name if it is a regular file and reports whether it
// answered.
func serveStaticFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		b, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		rs = bytes.NewReader(b)
	}
	if ct, ok := staticTypes[strings.ToLower(path.Ext(name))]; ok {
		w.Header().Set("Content-Type", ct)
	}
	switch {
	case name == "index.html":
		w.Header().Set("Cache-Control", "no-cache")
	case strings.HasPrefix(name, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	mod := st.ModTime()
	if mod.Unix() <= 0 {
		mod = time.Time{} // embed.FS has no mtime: send no Last-Modified
	}
	http.ServeContent(w, r, name, mod, rs)
	return true
}
