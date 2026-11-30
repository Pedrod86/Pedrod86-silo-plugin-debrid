package debrid

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fake serves canned JSON by "METHOD path" and records requests.
type fake struct {
	mu     sync.Mutex
	t      *testing.T
	routes map[string]string
	seen   []*http.Request
	bodies []string
}

func newFake(t *testing.T, routes map[string]string) (*fake, *httptest.Server) {
	f := &fake{t: t, routes: routes}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, r)
		f.bodies = append(f.bodies, string(b))
		f.mu.Unlock()
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
			return
		}
		if strings.HasPrefix(body, "!") { // "!401 {...}"
			code := 500
			switch body[1:4] {
			case "401":
				code = 401
			case "204":
				code = 204
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, strings.TrimSpace(body[4:]))
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

var ctx = context.Background()

func TestRealDebrid(t *testing.T) {
	f, srv := newFake(t, map[string]string{
		"GET /user":                    `{"username":"pete","type":"premium","expiration":"2027-01-01T00:00:00.000Z"}`,
		"GET /torrents":                `[{"id":"ABC","filename":"Show.S01","bytes":2000,"progress":100,"status":"downloaded","added":"2026-11-20T10:00:00.000Z","links":["https://real-debrid.com/d/1","https://real-debrid.com/d/2"]},{"id":"DEF","filename":"Film","bytes":5,"progress":42,"status":"downloading","added":"2026-11-21T10:00:00.000Z","links":[]}]`,
		"GET /torrents/info/ABC":       `{"id":"ABC","filename":"Show.S01","bytes":2000,"status":"downloaded","links":["https://real-debrid.com/d/1","https://real-debrid.com/d/2"],"files":[{"id":1,"path":"/Show.S01/Show.S01E10.mkv","bytes":1000,"selected":1},{"id":2,"path":"/Show.S01/info.nfo","bytes":1,"selected":0},{"id":3,"path":"/Show.S01/Show.S01E02.mkv","bytes":999,"selected":1}]}`,
		"POST /unrestrict/link":        `{"id":"UNR","filename":"Show.S01E10.mkv","filesize":1000,"download":"https://cdn.rd/x/Show.S01E10.mkv","streamable":1}`,
		"GET /streaming/transcode/UNR": `{"apple":{"full":"https://cdn.rd/t/UNR.m3u8"},"liveMP4":{"full":"https://cdn.rd/t/UNR.mp4"}}`,
		"DELETE /torrents/delete/ABC":  "!204",
	})
	p := NewRealDebrid("rdkey", srv.Client())
	p.Base = srv.URL
	h := NewHubWith(p)

	accts := h.Accounts(ctx)
	if len(accts) != 1 || accts[0].User != "pete" || !accts[0].Premium || accts[0].Error != "" {
		t.Fatalf("account: %+v", accts)
	}
	if f.seen[0].Header.Get("Authorization") != "Bearer rdkey" {
		t.Fatalf("auth header %q", f.seen[0].Header.Get("Authorization"))
	}
	res := h.List(ctx, "", false)
	if len(res) != 1 || len(res[0].Items) != 2 || res[0].Error != "" {
		t.Fatalf("list: %+v", res)
	}
	if res[0].Items[0].ID != "DEF" || res[0].Items[0].Status != StatusDownloading || res[0].Items[1].Status != StatusReady {
		t.Fatalf("order/status: %+v", res[0].Items)
	}
	files, err := h.Files(ctx, "realdebrid", "ABC")
	if err != nil || len(files) != 2 {
		t.Fatalf("files: %v %+v", err, files)
	}
	// natural sort: E02 before E10, and links still matched by selection order
	if files[0].Name != "Show.S01E02.mkv" || files[0].ref != "https://real-debrid.com/d/2" || files[1].ref != "https://real-debrid.com/d/1" {
		t.Fatalf("file mapping: %+v", files)
	}
	s, err := h.Stream(ctx, "realdebrid", "ABC", "1")
	if err != nil || s.URL != "https://cdn.rd/x/Show.S01E10.mkv" || s.Browser != "https://cdn.rd/t/UNR.mp4" || s.HLS == "" {
		t.Fatalf("stream: %v %+v", err, s)
	}
	n := len(f.seen)
	if _, err := h.Stream(ctx, "realdebrid", "ABC", "1"); err != nil || len(f.seen) != n {
		t.Fatalf("stream should be cached")
	}
	if err := h.Delete(ctx, "realdebrid", "ABC"); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestRealDebridBadKeyAndNoKeyLeak(t *testing.T) {
	_, srv := newFake(t, map[string]string{"GET /torrents": `!401 {"error":"bad_token","error_code":8}`})
	p := NewRealDebrid("supersecret", srv.Client())
	p.Base = srv.URL
	res := NewHubWith(p).List(ctx, "", false)
	if res[0].Error == "" || strings.Contains(res[0].Error, "supersecret") || !strings.Contains(res[0].Error, "wrong or expired") {
		t.Fatalf("error: %q", res[0].Error)
	}
}

func TestAllDebrid(t *testing.T) {
	f, srv := newFake(t, map[string]string{
		"GET /v4/user":             `{"status":"success","data":{"user":{"username":"ad","isPremium":true,"premiumUntil":1893456000}}}`,
		"POST /v4.1/magnet/status": `{"status":"success","data":{"magnets":[{"id":11,"filename":"Movie","size":100,"status":"Ready","statusCode":4,"uploadDate":1700000000},{"id":12,"filename":"Other","size":100,"downloaded":25,"status":"Downloading","statusCode":1,"uploadDate":1700000100}]}}`,
		"POST /v4/magnet/files":    `{"status":"success","data":{"magnets":[{"id":"11","files":[{"n":"Movie","e":[{"n":"Movie.2020.mp4","s":90,"l":"https://alldebrid.com/f/abc"},{"n":"Subs","e":[{"n":"en.srt","s":1,"l":"https://alldebrid.com/f/srt"}]}]}]}]}}`,
		"POST /v4/link/unlock":     `{"status":"success","data":{"link":"https://cdn.ad/Movie.2020.mp4","filename":"Movie.2020.mp4","filesize":90}}`,
		"POST /v4/magnet/upload":   `{"status":"success","data":{"magnets":[{"error":{"code":"MAGNET_INVALID_URI","message":"This magnet is not valid"}}]}}`,
		"POST /v4/magnet/delete":   `{"status":"error","error":{"code":"MAGNET_INVALID_ID","message":"Invalid magnet ID"}}`,
	})
	p := NewAllDebrid("adkey", srv.Client())
	p.Base = srv.URL
	h := NewHubWith(p)
	if a := h.Accounts(ctx)[0]; a.User != "ad" || !a.Premium {
		t.Fatalf("account %+v", a)
	}
	items := h.List(ctx, "", false)[0].Items
	if len(items) != 2 || items[0].ID != "12" || items[0].Progress != 25 || items[1].Status != StatusReady {
		t.Fatalf("items %+v", items)
	}
	files, err := h.Files(ctx, "alldebrid", "11")
	if err != nil || len(files) != 2 || files[0].Path != "Movie/Movie.2020.mp4" || !files[0].Video || files[1].Video {
		t.Fatalf("files %v %+v", err, files)
	}
	if !strings.Contains(f.bodies[len(f.bodies)-1], "id%5B%5D=11") {
		t.Fatalf("files body %q", f.bodies[len(f.bodies)-1])
	}
	s, err := h.Stream(ctx, "alldebrid", "11", files[0].ID)
	if err != nil || s.URL != "https://cdn.ad/Movie.2020.mp4" {
		t.Fatalf("stream %v %+v", err, s)
	}
	if err := h.Add(ctx, "alldebrid", "magnet:?xt=urn:btih:x"); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("add error %v", err)
	}
	if err := h.Delete(ctx, "alldebrid", "99"); err == nil || !strings.Contains(err.Error(), "Invalid magnet ID") {
		t.Fatalf("delete error %v", err)
	}
	if err := h.Add(ctx, "alldebrid", "https://example.com/file"); err == nil {
		t.Fatalf("AllDebrid should refuse non-magnets")
	}
}

func TestTorBox(t *testing.T) {
	f, srv := newFake(t, map[string]string{
		"GET /user/me":                  `{"success":true,"data":{"email":"me@x.com","plan":2,"premium_expires_at":"2027-02-01T00:00:00Z"}}`,
		"GET /torrents/mylist":          `{"success":true,"data":[{"id":5,"name":"Film","size":100,"download_state":"cached","progress":1,"created_at":"2026-11-25T00:00:00Z","download_finished":true,"download_present":true,"files":[{"id":0,"name":"Film/Film.mkv","short_name":"Film.mkv","size":99},{"id":1,"name":"Film/Sample.mkv","short_name":"Sample.mkv","size":1}]}]}`,
		"GET /usenet/mylist":            `{"success":false,"error":"PLAN_RESTRICTED","detail":"Usenet needs Pro"}`,
		"GET /webdl/mylist":             `{"success":true,"data":[{"id":9,"name":"Clip","size":10,"download_state":"downloading","progress":0.5,"created_at":"2026-11-26T00:00:00Z","files":[]}]}`,
		"GET /torrents/requestdl":       `{"success":true,"data":"https://store.torbox.app/dl/Film.mkv"}`,
		"POST /torrents/controltorrent": `{"success":true,"data":null}`,
		"POST /torrents/createtorrent":  `{"success":true,"data":{"torrent_id":6}}`,
		"POST /webdl/createwebdownload": `{"success":true,"data":{}}`,
	})
	p := NewTorBox("tbkey", srv.Client())
	p.Base = srv.URL
	h := NewHubWith(p)
	if a := h.Accounts(ctx)[0]; !a.Premium || a.User != "me@x.com" {
		t.Fatalf("account %+v", a)
	}
	r := h.List(ctx, "", false)[0]
	if r.Error != "" || len(r.Items) != 2 || r.Items[0].ID != "w:9" || r.Items[0].Progress != 50 || r.Items[1].ID != "t:5" || r.Items[1].Videos != 1 {
		t.Fatalf("list %+v", r)
	}
	files, err := h.Files(ctx, "torbox", "t:5")
	if err != nil || len(files) != 2 || !files[0].Video || files[1].Video {
		t.Fatalf("files %v %+v", err, files)
	}
	s, err := h.Stream(ctx, "torbox", "t:5", "0")
	if err != nil || s.URL != "https://store.torbox.app/dl/Film.mkv" {
		t.Fatalf("stream %v %+v", err, s)
	}
	last := f.seen[len(f.seen)-1].URL.Query()
	if last.Get("torrent_id") != "5" || last.Get("file_id") != "0" || last.Get("token") != "tbkey" {
		t.Fatalf("requestdl query %v", last)
	}
	if err := h.Delete(ctx, "torbox", "t:5"); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &body)
	if body["torrent_id"] != float64(5) || body["operation"] != "delete" {
		t.Fatalf("control body %v", body)
	}
	if err := h.Add(ctx, "torbox", "0123456789abcdef0123456789abcdef01234567"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.bodies[len(f.bodies)-1], "magnet:?xt=urn:btih:0123456789abcdef") {
		t.Fatalf("hash not turned into magnet: %q", f.bodies[len(f.bodies)-1])
	}
	if err := h.Add(ctx, "torbox", "https://host.example/file.mkv"); err != nil {
		t.Fatal(err)
	}
	if f.seen[len(f.seen)-1].URL.Path != "/webdl/createwebdownload" {
		t.Fatalf("link went to %s", f.seen[len(f.seen)-1].URL.Path)
	}
}

func TestPremiumize(t *testing.T) {
	f, srv := newFake(t, map[string]string{
		"GET /account/info":  `{"status":"success","customer_id":123,"premium_until":1893456000}`,
		"GET /transfer/list": `{"status":"success","transfers":[{"id":"tr1","name":"Busy","status":"running","progress":0.3},{"id":"tr2","name":"Done","status":"finished","progress":1}]}`,
		"GET /item/listall":  `{"status":"success","files":[{"id":"f1","name":"Ep1.mkv","size":10,"created_at":1700000000,"path":"Show/Ep1.mkv"},{"id":"f2","name":"Ep2.mkv","size":10,"created_at":1700000500,"path":"Show/Ep2.mkv"},{"id":"f3","name":"Film.mp4","size":50,"created_at":1600000000,"path":"Film.mp4"}]}`,
		"GET /item/details":  `{"status":"success","id":"f1","name":"Ep1.mkv","size":10,"link":"https://pm.cdn/Ep1.mkv","stream_link":"https://pm.cdn/Ep1.mp4"}`,
	})
	p := NewPremiumize("pmkey", srv.Client())
	p.Base = srv.URL
	h := NewHubWith(p)
	if a := h.Accounts(ctx)[0]; !a.Premium || a.Error != "" {
		t.Fatalf("account %+v", a)
	}
	if f.seen[0].URL.Query().Get("apikey") != "pmkey" {
		t.Fatalf("apikey missing")
	}
	items := h.List(ctx, "", false)[0].Items
	if len(items) != 3 {
		t.Fatalf("items %+v", items)
	}
	var show Item
	for _, it := range items {
		if it.ID == "c:Show" {
			show = it
		}
	}
	if show.Videos != 2 || show.Size != 20 {
		t.Fatalf("show group %+v", show)
	}
	files, err := h.Files(ctx, "premiumize", "c:Show")
	if err != nil || len(files) != 2 || files[0].Name != "Ep1.mkv" {
		t.Fatalf("files %v %+v", err, files)
	}
	s, err := h.Stream(ctx, "premiumize", "c:Show", "f1")
	if err != nil || s.Browser != "https://pm.cdn/Ep1.mp4" || s.URL != "https://pm.cdn/Ep1.mkv" {
		t.Fatalf("stream %v %+v", err, s)
	}
}

func TestDebridLinkAndOffcloud(t *testing.T) {
	_, srv := newFake(t, map[string]string{
		"GET /account/infos":        `{"success":true,"value":{"username":"dl","accountType":1,"premiumLeft":5000}}`,
		"GET /seedbox/list":         `{"success":true,"value":[{"id":"s1","name":"Film","totalSize":10,"downloadPercent":100,"created":1700000000,"files":[{"id":"x1","name":"Film.mkv","size":10,"downloadUrl":"https://dl.cdn/Film.mkv"}]}],"pagination":{"page":0,"pages":1,"next":-1}}`,
		"DELETE /seedbox/s1/remove": `{"success":true,"value":["s1"]}`,
	})
	dl := NewDebridLink("dlkey", srv.Client())
	dl.Base = srv.URL
	h := NewHubWith(dl)
	items := h.List(ctx, "", false)[0].Items
	if len(items) != 1 || items[0].Status != StatusReady || items[0].Videos != 1 {
		t.Fatalf("dl items %+v", items)
	}
	s, err := h.Stream(ctx, "debridlink", "s1", "x1")
	if err != nil || s.URL != "https://dl.cdn/Film.mkv" {
		t.Fatalf("dl stream %v %+v", err, s)
	}
	if err := h.Delete(ctx, "debridlink", "s1"); err != nil {
		t.Fatal(err)
	}

	_, srv2 := newFake(t, map[string]string{
		"GET /account/info":     `{"user_id":"u1","is_premium":true,"expiration_date":"2027-01-01"}`,
		"GET /cloud/history":    `[{"requestId":"r1","fileName":"Film","status":"downloaded","createdOn":"2026-11-01T00:00:00Z"}]`,
		"GET /cloud/explore/r1": `{"files":[{"id":"1","name":"Film.mkv","size":10,"path":"Film/Film.mkv","url":"https://oc.cdn/Film.mkv"}]}`,
	})
	oc := NewOffcloud("ockey", srv2.Client())
	oc.Base = srv2.URL
	h2 := NewHubWith(oc)
	if a := h2.Accounts(ctx)[0]; a.User != "u1" || !a.Premium {
		t.Fatalf("oc account %+v", a)
	}
	s, err = h2.Stream(ctx, "offcloud", "r1", "1")
	if err != nil || s.URL != "https://oc.cdn/Film.mkv" {
		t.Fatalf("oc stream %v %+v", err, s)
	}
	if err := h2.Delete(ctx, "offcloud", "r1"); err == nil {
		t.Fatal("offcloud delete should be unsupported")
	}
}

func TestHubIsolatesFailingService(t *testing.T) {
	_, ok := newFake(t, map[string]string{"GET /seedbox/list": `{"success":true,"value":[],"pagination":{"next":-1}}`})
	dl := NewDebridLink("k", ok.Client())
	dl.Base = ok.URL
	rd := NewRealDebrid("k", &http.Client{})
	rd.Base = "http://127.0.0.1:1" // nothing listening
	res := NewHubWith(rd, dl).List(ctx, "", false)
	if len(res) != 2 || res[0].Error == "" || res[1].Error != "" || res[0].Items == nil {
		t.Fatalf("results %+v", res)
	}
	if strings.Contains(res[0].Error, "127.0.0.1:1/torrents") {
		t.Fatalf("error leaks URL: %s", res[0].Error)
	}
}

func TestHelpers(t *testing.T) {
	for name, want := range map[string]bool{"a.mkv": true, "A.MP4": true, "sample.mkv": false, "x.nfo": false, "dir/Show.S01E01.avi": true, "x.iso": false} {
		if IsVideo(name) != want {
			t.Errorf("IsVideo(%q) = %v", name, !want)
		}
	}
	if !IsMagnet("magnet:?xt=urn:btih:abc") || !IsMagnet("0123456789abcdef0123456789abcdef01234567") || IsMagnet("https://x.com") {
		t.Error("IsMagnet")
	}
	if !naturalLess("ep2", "ep10") || naturalLess("ep10", "ep2") || !naturalLess("a", "b") {
		t.Error("naturalLess")
	}
	if NewHub(Keys{TorBox: " k ", RealDebrid: ""}, nil).Services()[0].ID() != "torbox" {
		t.Error("NewHub keys")
	}
}
