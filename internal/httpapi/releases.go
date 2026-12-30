package httpapi

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The deployer atomically replaces a relative symlink named for this
// backend version. Rolling back the binary also rolls back its UI.
// Only built, immutable public files belong here. Never mount application data.
func releaseHandler(dir, version string, embedded fs.FS) http.Handler {
	fallback := serveStatic(embedded)
	if dir == "" || !releaseName(version) {
		return fallback
	}
	var mu sync.Mutex
	var current string
	var handler http.Handler
	selectHandler := func() http.Handler {
		mu.Lock()
		defer mu.Unlock()
		target, err := os.Readlink(filepath.Join(dir, version))
		if err != nil || !releaseName(target) {
			return fallback
		}
		if target == current {
			return handler
		}
		assets := releaseFS(filepath.Join(dir, target))
		if info, err := fs.Stat(assets, "index.html"); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fallback
		}
		current, handler = target, serveStatic(assets)
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { selectHandler().ServeHTTP(w, r) })
}

func releaseName(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "/\\")
}

type releaseFS string

func (dir releaseFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	return os.OpenInRoot(string(dir), name)
}
