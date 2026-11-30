package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type staticHandler struct {
	dir string
}

func newStatic(dir string) http.Handler {
	return &staticHandler{dir: dir}
}

func (h *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	info, err := os.Stat(h.dir)
	if err != nil || !info.IsDir() {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><title>Mailshow</title><body style="font-family:sans-serif;padding:48px"><h1>Mailshow 接口已运行</h1><p>前端还没有构建。在项目目录执行 <code>cd web && npm install && npm run build</code> 后刷新。</p></body>`))
		return
	}
	rel := strings.TrimPrefix(filepath.Clean("/"+r.URL.Path), string(filepath.Separator))
	rel = strings.TrimPrefix(rel, "/")
	if rel == "." || rel == "" {
		rel = "index.html"
	}
	full := filepath.Join(h.dir, filepath.FromSlash(rel))
	root, _ := filepath.Abs(h.dir)
	abs, err := filepath.Abs(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	check, err := filepath.Rel(root, abs)
	if err != nil || strings.HasPrefix(check, "..") {
		http.NotFound(w, r)
		return
	}
	if st, err := os.Stat(abs); err == nil && !st.IsDir() {
		if rel == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFile(w, r, abs)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(h.dir, "index.html"))
}
