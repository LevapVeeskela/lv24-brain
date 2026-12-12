package httpapi

import (
	"bytes"
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/adapters/webconsole"
)

// consoleRoute labels console requests in the request log and the metrics:
// never the raw path, which would carry client routes and query strings.
const consoleRoute = "console"

// NotFoundHandler answers the JSON 404 envelope of unknown routes. The web
// console uses it for files that do not exist.
func NotFoundHandler() http.Handler {
	return http.HandlerFunc(writeRouteNotFound)
}

func writeRouteNotFound(w http.ResponseWriter, _ *http.Request) {
	writeErrorCode(w, http.StatusNotFound, "not_found", "route not found")
}

// dispatch chooses the handler of a request and its route label. Every
// registered route keeps precedence. For a request no route matched the
// router still decides 405 (the path exists with another method) and
// redirects to the clean path; what it would answer with 404 goes to the
// console when it is enabled and the path is not reserved (the API namespace
// and probe-like names, webconsole.ReservedPath), and gets the JSON 404
// envelope otherwise.
func (a *API) dispatch(mux *http.ServeMux, r *http.Request) (http.Handler, string) {
	_, pattern := mux.Handler(r)
	if pattern != "" {
		return mux, routeLabel(pattern)
	}
	if a.cfg.Console != nil && !webconsole.ReservedPath(r.URL.Path) {
		return unmatchedHandler{mux: mux, notFound: a.cfg.Console}, consoleRoute
	}
	return unmatchedHandler{mux: mux, notFound: NotFoundHandler()}, unmatchedRoute
}

// unmatchedHandler serves a request no pattern matched. The router decides
// between 404, 405 (a pattern matches the path with another method) and a
// redirect to the clean path into a buffer; its plain-text 404 is replaced
// by notFound (the console or the JSON envelope).
type unmatchedHandler struct {
	mux      *http.ServeMux
	notFound http.Handler
}

func (h unmatchedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	buffer := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	h.mux.ServeHTTP(buffer, r)
	if buffer.status == http.StatusNotFound {
		h.notFound.ServeHTTP(w, r)
		return
	}
	for name, values := range buffer.header {
		w.Header()[name] = values
	}
	w.WriteHeader(buffer.status)
	_, _ = w.Write(buffer.body.Bytes())
}

// bufferedResponse holds the router's short answer to an unmatched request.
type bufferedResponse struct {
	header      http.Header
	status      int
	wroteHeader bool
	body        bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if !b.wroteHeader {
		b.status, b.wroteHeader = status, true
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}
