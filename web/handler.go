// Package web serves the Debrid page, its JSON API and M3U playlists.
package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"silo-plugin-debrid/debrid"
)

//go:embed index.html
var indexHTML []byte

// Prefix is the path segment every route lives under.
const Prefix = "/debrid"

// Settings come from the plugin's admin settings.
type Settings struct {
	// Access is "admins" (only Silo admins see the page) or "everyone"
	// (every signed-in user can browse and play; only admins add or delete).
	Access string `json:"access"`
	// VideosOnly hides non-video files by default.
	VideosOnly bool `json:"videos_only"`
}

// Handler serves everything under Prefix. Both funcs are read per request
// so a reconfigured plugin takes effect immediately.
type Handler struct {
	Hub      func() *debrid.Hub
	Settings func() Settings
}

// Headers the Silo host sets from its own session on proxied requests.
const (
	headerUserID   = "X-Silo-User-Id"
	headerUserRole = "X-Silo-User-Role"
)

// jsonPost reports whether a POST carries a JSON body. A cross-site HTML
// form can't send application/json, and a cross-site fetch that does needs a
// CORS preflight, so requiring it blocks CSRF. (Silo's plugin proxy only
// forwards a few standard headers, so a custom header like X-Debrid-Hub
// never reaches the plugin and can't be used for this.)
func jsonPost(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

type viewer struct {
	known bool // the host told us who this is
	admin bool
}

func viewerOf(r *http.Request) viewer {
	id := strings.TrimSpace(r.Header.Get(headerUserID))
	if id == "" || id == "0" {
		// Hosts that predate viewer headers only reach this route for
		// signed-in users (access: authenticated); treat them as the owner.
		return viewer{known: false, admin: true}
	}
	return viewer{known: true, admin: strings.EqualFold(r.Header.Get(headerUserRole), "admin")}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if i := strings.Index(p, Prefix); i >= 0 {
		p = p[i+len(Prefix):]
	}
	p = "/" + strings.Trim(p, "/")
	set := h.Settings()
	v := viewerOf(r)
	if !v.admin && set.Access != "everyone" {
		if p == "/" || p == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>TorBox Setup</title><body style="font:16px system-ui;background:#0b0f1a;color:#dfe6f5;display:grid;place-items:center;height:100vh;margin:0"><p>TorBox Setup is only available to Silo admins.</p>`)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Debrid is only available to Silo admins"})
		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPost:
		if !jsonPost(r) {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "send the request as JSON"})
			return
		}
		if !v.admin {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "only Silo admins can add or remove downloads"})
			return
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	r = r.WithContext(ctx)

	switch {
	case p == "/" || p == "/index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(indexHTML)
	case p == "/api/state" && r.Method != http.MethodPost:
		h.state(w, r, v, set)
	case p == "/api/items" && r.Method != http.MethodPost:
		h.items(w, r)
	case p == "/api/files" && r.Method != http.MethodPost:
		h.files(w, r)
	case p == "/api/stream" && r.Method != http.MethodPost:
		h.stream(w, r)
	case (p == "/playlist.m3u" || p == "/playlist.m3u8") && r.Method != http.MethodPost:
		h.playlist(w, r)
	case p == "/api/add" && r.Method == http.MethodPost:
		h.add(w, r)
	case p == "/api/delete" && r.Method == http.MethodPost:
		h.delete(w, r)
	case p == "/healthz":
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (h *Handler) state(w http.ResponseWriter, r *http.Request, v viewer, set Settings) {
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":    h.Hub().Accounts(r.Context()),
		"can_manage":  v.admin,
		"videos_only": set.VideosOnly,
		"services":    serviceNames(),
	})
}

func serviceNames() map[string]string {
	return map[string]string{
		"realdebrid": "Real-Debrid", "alldebrid": "AllDebrid", "torbox": "TorBox",
		"premiumize": "Premiumize", "debridlink": "Debrid-Link", "offcloud": "Offcloud",
	}
}

func (h *Handler) items(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res := h.Hub().List(r.Context(), q.Get("service"), q.Get("fresh") == "1")
	writeJSON(w, http.StatusOK, map[string]any{"services": res})
}

func (h *Handler) files(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	files, err := h.Hub().Files(r.Context(), q.Get("service"), q.Get("id"))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s, err := h.Hub().Stream(r.Context(), q.Get("service"), q.Get("id"), q.Get("file"))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s)
}

// playlist writes an M3U of an item's videos (or one file) for VLC, Kodi,
// Infuse, mpv and friends. Links come straight from the service and expire
// after a few hours, like the service's own links.
func (h *Handler) playlist(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service, id, only := q.Get("service"), q.Get("id"), q.Get("file")
	hub := h.Hub()
	files, err := hub.Files(r.Context(), service, id)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	n := 0
	var firstErr error
	for _, f := range files {
		if only != "" && f.ID != only {
			continue
		}
		if only == "" && !f.Video {
			continue
		}
		if n >= 60 {
			break
		}
		s, err := hub.Stream(r.Context(), service, id, f.ID)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		fmt.Fprintf(&b, "#EXTINF:-1,%s\n%s\n", oneLine(f.Name), s.URL)
		n++
	}
	if n == 0 {
		msg := "no playable videos in this download"
		if firstErr != nil {
			msg = firstErr.Error()
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
		return
	}
	name := safeFilename(q.Get("name"))
	if name == "" {
		name = "debrid"
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.m3u"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, b.String())
}

type actionBody struct {
	Service string `json:"service"`
	Source  string `json:"source"`
	ID      string `json:"id"`
}

func readAction(r *http.Request) (actionBody, error) {
	var a actionBody
	err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&a)
	return a, err
}

func (h *Handler) add(w http.ResponseWriter, r *http.Request) {
	a, err := readAction(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if err := h.Hub().Add(r.Context(), a.Service, a.Source); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	a, err := readAction(r)
	if err != nil || a.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if err := h.Hub().Delete(r.Context(), a.Service, a.ID); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func oneLine(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

func safeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == ' ':
			b.WriteRune(r)
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
