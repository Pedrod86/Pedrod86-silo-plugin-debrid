// Command plugin is the Debrid Hub plugin for Silo: one page to browse and
// play downloads from Real-Debrid, AllDebrid, TorBox, Premiumize,
// Debrid-Link and Offcloud.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"google.golang.org/protobuf/types/known/structpb"

	"silo-plugin-debrid/debrid"
	"silo-plugin-debrid/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

type state struct {
	hub      *debrid.Hub
	settings web.Settings
}

var current atomic.Pointer[state]

func load() *state {
	if s := current.Load(); s != nil {
		return s
	}
	s := build(nil)
	current.CompareAndSwap(nil, s)
	return current.Load()
}

// configure rebuilds everything from the admin settings. The host calls it
// once per start and restarts the plugin when settings change.
func configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	current.Store(build(entries))
	return nil
}

func build(entries []*pluginv1.ConfigEntry) *state {
	cfg := map[string]string{}
	for _, e := range entries {
		cfg[strings.TrimSpace(e.GetKey())] = configString(e.GetValue())
	}
	hub := debrid.NewHub(debrid.Keys{
		RealDebrid: cfg["realdebrid_api_key"],
		AllDebrid:  cfg["alldebrid_api_key"],
		TorBox:     cfg["torbox_api_key"],
		Premiumize: cfg["premiumize_api_key"],
		DebridLink: cfg["debridlink_api_key"],
		Offcloud:   cfg["offcloud_api_key"],
	}, &http.Client{Timeout: 25 * time.Second})
	access := "admins"
	if strings.EqualFold(cfg["access"], "everyone") {
		access = "everyone"
	}
	return &state{hub: hub, settings: web.Settings{Access: access, VideosOnly: isOn(cfg["videos_only"], true)}}
}

func isOn(v string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "yes", "1":
		return true
	case "off", "false", "no", "0":
		return false
	}
	return def
}

func configString(s *structpb.Struct) string {
	if s == nil {
		return ""
	}
	if v, ok := s.GetFields()["value"]; ok {
		switch x := v.AsInterface().(type) {
		case string:
			return strings.TrimSpace(x)
		case bool:
			return strconv.FormatBool(x)
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return ""
}

// ---------- http_routes.v1 ----------

type routesServer struct {
	pluginv1.UnimplementedHttpRoutesServer
	handler http.Handler
}

// Handle replays the host's request against the stdlib handler.
func (s routesServer) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	vals := url.Values{}
	for k, v := range req.GetQuery().GetFields() {
		switch x := v.AsInterface().(type) {
		case string:
			vals.Set(k, x)
		case bool:
			vals.Set(k, strconv.FormatBool(x))
		case float64:
			vals.Set(k, strconv.FormatFloat(x, 'f', -1, 64))
		case []any:
			for _, e := range x {
				if str, ok := e.(string); ok {
					vals.Add(k, str)
				}
			}
		}
	}
	path := req.GetPath()
	if p, q, ok := strings.Cut(path, "?"); ok { // some hosts pass the raw query in path
		path = p
		if extra, err := url.ParseQuery(q); err == nil {
			for k, v := range extra {
				if !vals.Has(k) {
					vals[k] = v
				}
			}
		}
	}
	method := req.GetMethod()
	if method == "" {
		method = http.MethodGet
	}
	u := &url.URL{Path: path, RawQuery: vals.Encode()}
	hr := httptest.NewRequest(method, u.String(), bytes.NewReader(req.GetBody())).WithContext(ctx)
	for k, v := range req.GetHeaders() {
		hr.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, hr)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	headers := map[string]string{}
	for k, v := range res.Header {
		headers[k] = strings.Join(v, ", ")
	}
	return &pluginv1.HandleHTTPResponse{StatusCode: int32(res.StatusCode), Headers: headers, Body: body}, nil
}

func main() {
	h := &web.Handler{
		Hub:      func() *debrid.Hub { return load().hub },
		Settings: func() web.Settings { return load().settings },
	}
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{HttpRoutes: routesServer{handler: h}},
		runtime.WithConfigure(configure),
	)
}
