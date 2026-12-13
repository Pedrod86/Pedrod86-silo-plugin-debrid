package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"silo-plugin-debrid/debrid"
)

// stub is an in-memory provider.
type stub struct{ deleted, added string }

func (s *stub) ID() string   { return "stub" }
func (s *stub) Name() string { return "Stub" }
func (s *stub) Account(context.Context) (debrid.Account, error) {
	return debrid.Account{User: "u", Premium: true, CanAdd: true, CanDel: true}, nil
}
func (s *stub) List(context.Context) ([]debrid.Item, error) {
	return []debrid.Item{{Service: "stub", ID: "1", Name: "Show", Status: debrid.StatusReady, Kind: "torrent"}}, nil
}
func (s *stub) Files(context.Context, string) ([]debrid.File, error) {
	return []debrid.File{{ID: "a", Name: "E01.mkv", Path: "Show/E01.mkv", Video: true}, {ID: "b", Name: "x.nfo", Path: "Show/x.nfo"}}, nil
}
func (s *stub) Resolve(_ context.Context, _ string, f debrid.File) (debrid.Stream, error) {
	return debrid.Stream{URL: "https://cdn.example/" + f.Name}, nil
}
func (s *stub) Add(_ context.Context, src string) error   { s.added = src; return nil }
func (s *stub) Delete(_ context.Context, id string) error { s.deleted = id; return nil }

func newHandler(access string) (*Handler, *stub) {
	st := &stub{}
	hub := debrid.NewHubWith(st)
	return &Handler{Hub: func() *debrid.Hub { return hub }, Settings: func() Settings { return Settings{Access: access, VideosOnly: true} }}, st
}

func do(h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var admin = map[string]string{"X-Silo-User-Id": "1", "X-Silo-User-Role": "admin"}
var user = map[string]string{"X-Silo-User-Id": "2", "X-Silo-User-Role": "user"}

func TestPageAndAPI(t *testing.T) {
	h, _ := newHandler("admins")
	for _, p := range []string{"/debrid", "/debrid/", "/api/v2/plugin-content/plugins/4/debrid"} {
		rec := do(h, "GET", p, "", admin)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>TorBox Setup</title>") {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	rec := do(h, "GET", "/debrid/api/state", "", admin)
	var st struct {
		Accounts  []debrid.Account `json:"accounts"`
		CanManage bool             `json:"can_manage"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if len(st.Accounts) != 1 || st.Accounts[0].Name != "Stub" || !st.CanManage {
		t.Fatalf("state %s", rec.Body.String())
	}
	rec = do(h, "GET", "/debrid/api/items", "", admin)
	if !strings.Contains(rec.Body.String(), `"name":"Show"`) {
		t.Fatalf("items %s", rec.Body.String())
	}
	rec = do(h, "GET", "/debrid/api/files?service=stub&id=1", "", admin)
	if strings.Contains(rec.Body.String(), "ref") || !strings.Contains(rec.Body.String(), "E01.mkv") {
		t.Fatalf("files %s", rec.Body.String())
	}
	rec = do(h, "GET", "/debrid/api/stream?service=stub&id=1&file=a", "", admin)
	if !strings.Contains(rec.Body.String(), "https://cdn.example/E01.mkv") {
		t.Fatalf("stream %s", rec.Body.String())
	}
	rec = do(h, "GET", "/debrid/playlist.m3u?service=stub&id=1&name=My%20Show!", "", admin)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "#EXTM3U\n#EXTINF:-1,E01.mkv\nhttps://cdn.example/E01.mkv") || strings.Contains(rec.Body.String(), "nfo") {
		t.Fatalf("m3u %d %q", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="My Show.m3u"` {
		t.Fatalf("disposition %q", cd)
	}
	rec = do(h, "GET", "/debrid/api/files?service=nope&id=1", "", admin)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "isn't connected") {
		t.Fatalf("unknown service %d %s", rec.Code, rec.Body.String())
	}
}

func TestAccessAndCSRF(t *testing.T) {
	h, st := newHandler("admins")
	if rec := do(h, "GET", "/debrid", "", user); rec.Code != 403 {
		t.Fatalf("non-admin page: %d", rec.Code)
	}
	if rec := do(h, "GET", "/debrid/api/items", "", user); rec.Code != 403 {
		t.Fatalf("non-admin api: %d", rec.Code)
	}
	// not JSON (a cross-site form post)
	form := map[string]string{"X-Silo-User-Id": "1", "X-Silo-User-Role": "admin", "Content-Type": "application/x-www-form-urlencoded"}
	if rec := do(h, "POST", "/debrid/api/delete", `{"service":"stub","id":"1"}`, form); rec.Code != 415 || st.deleted != "" {
		t.Fatalf("csrf: %d", rec.Code)
	}
	hdr := map[string]string{"X-Silo-User-Id": "1", "X-Silo-User-Role": "admin", "Content-Type": "application/json; charset=utf-8"}
	if rec := do(h, "POST", "/debrid/api/delete", `{"service":"stub","id":"1"}`, hdr); rec.Code != 200 || st.deleted != "1" {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(h, "POST", "/debrid/api/add", `{"service":"stub","source":" magnet:?xt=urn:btih:abc "}`, hdr); rec.Code != 200 || st.added != "magnet:?xt=urn:btih:abc" {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}

	h2, st2 := newHandler("everyone")
	if rec := do(h2, "GET", "/debrid/api/items", "", user); rec.Code != 200 {
		t.Fatalf("everyone browse: %d", rec.Code)
	}
	uhdr := map[string]string{"X-Silo-User-Id": "2", "X-Silo-User-Role": "user", "Content-Type": "application/json; charset=utf-8"}
	if rec := do(h2, "POST", "/debrid/api/delete", `{"service":"stub","id":"1"}`, uhdr); rec.Code != 403 || st2.deleted != "" {
		t.Fatalf("user delete should be refused: %d", rec.Code)
	}
	rec := do(h2, "GET", "/debrid/api/state", "", user)
	if !strings.Contains(rec.Body.String(), `"can_manage":false`) {
		t.Fatalf("state for user %s", rec.Body.String())
	}
}
