package httpapi

import (
	"net/http"
	"slices"
)

// routeMux is the server's ServeMux with a record of every pattern
// registered on it, public routes included, so the OpenAPI drift test can
// compare the document with what the server actually serves.
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func newRouteMux() *routeMux { return &routeMux{ServeMux: http.NewServeMux()} }

// Handle registers handler for pattern and records the pattern.
func (m *routeMux) Handle(pattern string, handler http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, handler)
}

// HandleFunc registers handler for pattern and records the pattern.
func (m *routeMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, handler)
}

// registered returns every pattern in registration order.
func (m *routeMux) registered() []string { return slices.Clone(m.patterns) }
