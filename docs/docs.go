package docs

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
)

//go:embed site/dist
var content embed.FS

// Server represents the local web server
type Server struct {
	Port   int
	Router *http.ServeMux
}

// NewServer creates a new server instance with the specified port
func NewServer(port int) *Server {
	return &Server{
		Port:   port,
		Router: http.NewServeMux(),
	}
}

// Start initializes and starts the web server
func (s *Server) Start() error {
	// Get the public directory as a sub-filesystem
	publicFS, err := fs.Sub(content, "site/dist")
	if err != nil {
		return fmt.Errorf("failed to get public subfolder: %w", err)
	}

	s.Router.Handle("/", logMiddleware(newHandler(publicFS)))

	addr := fmt.Sprintf(":%d", s.Port)
	logger.Infof("Starting documentation server at %s", addr)

	server := &http.Server{
		Addr:         addr,
		Handler:      s.Router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	return server.ListenAndServe()
}

// base is the path the built site lives under (base in
// site/.vitepress/config.mjs). In a browser its pages only work there: at
// another address, a page replaces itself with the site's own 404.
const base = "/ai-studio"

// newHandler serves the built site, with and without base in the address. An
// address that names a page without .html is redirected to the page. One with
// .html is served, also without base: a reverse proxy that publishes the site
// at base may take base off, and a redirect would then never end.
func newHandler(site fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(site))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == base {
			path = "/"
		} else if strings.HasPrefix(path, base+"/") {
			path = strings.TrimPrefix(path, base)
		}
		// The target is base and the name of a page that exists, so it
		// never leads to another host.
		if isPage(site, path+".html") {
			target := url.URL{Path: base + path + ".html", RawQuery: r.URL.RawQuery}
			http.Redirect(w, r, target.String(), http.StatusFound)
			return
		}
		r.URL.Path = path
		fileServer.ServeHTTP(w, r)
	})
}

// isPage reports whether path is a file of the site.
func isPage(site fs.FS, path string) bool {
	info, err := fs.Stat(site, strings.TrimPrefix(path, "/"))
	return err == nil && !info.IsDir()
}

// logMiddleware adds basic request logging
func logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// start := time.Now()
		next.ServeHTTP(w, r)
		// fmt.Printf("%s %s %s\n", r.Method, r.URL.Path, time.Since(start))
	})
}
