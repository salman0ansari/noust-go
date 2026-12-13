// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package panel

import (
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// Only files in the checked-in public Vite build can be served. Do not use
// FileServer here: no directory listings or redirects, including for assets.
// The index is the fallback for GET/HEAD bookmarks, never for machine paths.
func (p *panel) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		notFound(w)
		return
	}
	name := r.URL.Path[1:]
	immutable := false
	contentType := ""
	switch name {
	case "favicon.svg":
		contentType = "image/svg+xml"
	case "apple-touch-icon.png", "favicon-32.png", "icon-192.png", "icon-512.png":
		contentType = "image/png"
	case "third-party-licenses.txt":
		contentType = "text/plain; charset=utf-8"
	case "assets":
		notFound(w)
		return
	default:
		if file, asset := strings.CutPrefix(name, "assets/"); asset {
			if strings.Contains(file, "/") || strings.HasPrefix(file, ".") {
				notFound(w)
				return
			}
			switch path.Ext(file) {
			case ".js":
				contentType = "text/javascript; charset=utf-8"
			case ".css":
				contentType = "text/css; charset=utf-8"
			case ".woff2":
				contentType = "font/woff2"
			case ".svg":
				contentType = "image/svg+xml"
			default:
				notFound(w)
				return
			}
			immutable = true
		} else {
			name = "index.html"
			contentType = "text/html; charset=utf-8"
		}
	}
	var body []byte
	var err error
	if p.assets != nil {
		body, err = fs.ReadFile(p.assets, name)
	}
	if p.assets == nil || err != nil {
		if name == "index.html" {
			fail(w, 503, "internal", "Console build unavailable")
		} else {
			notFound(w)
		}
		return
	}
	w.Header().Set("Content-Type", contentType)
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(200)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
