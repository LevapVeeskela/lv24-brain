// Package webconsole serves the browser console (S5 §4): the files of the
// Vite build embedded from dist/, with an index.html fallback for client
// routes. When the build is absent (dist/ holds only .keep) it serves a
// placeholder page, so `go build ./...` works without Node.
//
// The handler never decides about API routes: the HTTP API passes it only
// requests that no API or probe route matched, and the handler refuses the
// reserved paths (ReservedPath) again as a second line of defence.
package webconsole

import (
	"bytes"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed all:dist placeholder.html
var embedded embed.FS

// Header values sent on every console response (S5 §4.1).
const (
	ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'"
	cacheImmutable        = "public, max-age=31536000, immutable"
	cacheRevalidate       = "no-cache"
	indexFile             = "index.html"
	assetsDir             = "assets"
)

// contentTypes fixes the media types of the build's files: the platform
// MIME table differs between hosts (Windows maps .js from the registry).
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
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
	".otf":         "font/otf",
	".txt":         "text/plain; charset=utf-8",
	".wasm":        "application/wasm",
}

// Embedded returns the build output compiled into the binary: the contents
// of dist/ (index.html and assets/ after `npm run build`, only .keep
// otherwise).
func Embedded() fs.FS {
	files, err := fs.Sub(embedded, "dist")
	if err != nil {
		// fs.Sub fails only on an invalid literal name.
		panic("webconsole: " + err.Error())
	}
	return files
}

// Placeholder returns the page served when the build is absent.
func Placeholder() []byte {
	page, err := embedded.ReadFile("placeholder.html")
	if err != nil {
		panic("webconsole: " + err.Error())
	}
	return page
}

// Options configure the handler.
type Options struct {
	// Files is the build output; nil or a set without index.html serves
	// the placeholder for the index and every client route.
	Files fs.FS
	// NotFound answers unknown files; nil uses http.NotFound. The HTTP API
	// passes its JSON error envelope.
	NotFound http.Handler
}

// Handler serves the console.
type Handler struct {
	files       fs.FS
	notFound    http.Handler
	index       []byte
	placeholder bool
}

// New builds the handler. It reads index.html once: the embedded build does
// not change while the process runs.
func New(opts Options) (*Handler, error) {
	h := &Handler{files: opts.Files, notFound: opts.NotFound}
	if h.notFound == nil {
		h.notFound = http.HandlerFunc(http.NotFound)
	}
	if h.files != nil {
		index, err := fs.ReadFile(h.files, indexFile)
		switch {
		case err == nil:
			h.index = index
		case errors.Is(err, fs.ErrNotExist):
		default:
			return nil, err
		}
	}
	if h.index == nil {
		h.index = Placeholder()
		h.placeholder = true
	}
	return h, nil
}

// Built reports whether a console build (index.html) is present.
func (h *Handler) Built() bool { return !h.placeholder }

// ServeHTTP serves GET and HEAD: a file of the build by its exact path, or
// index.html for an extension-less client route. Any other method gets the
// not-found answer: the console has no routes of its own to refuse a method
// for, and the HTTP API keeps its 405 for real routes before calling it.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w.Header())
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.notFound.ServeHTTP(w, r)
		return
	}
	name, ok := requestName(r)
	if !ok {
		h.notFound.ServeHTTP(w, r)
		return
	}
	if name == "" || name == indexFile {
		h.serveIndex(w, r)
		return
	}
	if content, found := h.file(name); found {
		cache := cacheRevalidate
		if inAssets(name) {
			cache = cacheImmutable
		}
		serve(w, r, name, content, cache)
		return
	}
	if inAssets(name) || path.Ext(name) != "" {
		h.notFound.ServeHTTP(w, r)
		return
	}
	h.serveIndex(w, r)
}

func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	serve(w, r, indexFile, h.index, cacheRevalidate)
}

// file returns the content of a regular file of the build.
func (h *Handler) file(name string) ([]byte, bool) {
	if h.files == nil || h.placeholder {
		return nil, false
	}
	info, err := fs.Stat(h.files, name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	content, err := fs.ReadFile(h.files, name)
	if err != nil {
		return nil, false
	}
	return content, true
}

// requestName maps the request path to a name inside the build, or reports
// false for a path that must never be served: a reserved path, an encoded slash
// or other escaped separator, a backslash, a dot segment or a dotfile.
func requestName(r *http.Request) (string, bool) {
	raw := r.URL.Path
	if raw == "" || raw[0] != '/' || ReservedPath(raw) {
		return "", false
	}
	// RawPath is set only when the escaped form differs from the default
	// encoding, which is how %2F and friends arrive.
	if r.URL.RawPath != "" || strings.ContainsAny(raw, "\\\x00") {
		return "", false
	}
	name := strings.TrimPrefix(raw, "/")
	if name == "" {
		return "", true
	}
	// A client route may end in one slash (/sessions/); files never do.
	trimmed := strings.TrimSuffix(name, "/")
	if !fs.ValidPath(trimmed) {
		return "", false
	}
	for _, segment := range strings.Split(trimmed, "/") {
		if strings.HasPrefix(segment, ".") {
			return "", false
		}
	}
	if trimmed != name && path.Ext(trimmed) != "" {
		return "", false
	}
	return trimmed, true
}

func inAssets(name string) bool {
	return name == assetsDir || strings.HasPrefix(name, assetsDir+"/")
}

func setSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", ContentSecurityPolicy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
}

func serve(w http.ResponseWriter, r *http.Request, name string, content []byte, cache string) {
	contentType, ok := contentTypes[strings.ToLower(path.Ext(name))]
	if !ok {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cache)
	// A zero time sends no Last-Modified: the embedded files carry none.
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
}
