// Package consoleui 嵌入编译后的管理后台前端静态资源（web/console/dist），供 Gateway 挂载在 /console/。
package consoleui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed dist/*
var distFS embed.FS

// Handler 返回挂载在 prefix（如 "/console/"）下的 SPA 静态文件处理器。
func Handler(prefix string) http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, prefix)
		rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
		if rel != "" {
			if f, err := sub.Open(rel); err == nil {
				_ = f.Close()
				http.StripPrefix(prefix, fileServer).ServeHTTP(w, r)
				return
			}
		}
		// SPA fallback 到 index.html
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		fileServer.ServeHTTP(w, r2)
	})
}
