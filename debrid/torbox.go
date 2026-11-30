package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// TorBox is https://torbox.app (API docs: https://api-docs.torbox.app).
// It covers torrents, Usenet downloads and web downloads.
type TorBox struct {
	api  *api
	key  string
	Base string
}

func NewTorBox(key string, client *http.Client) *TorBox {
	return &TorBox{api: bearer("TorBox", key, client), key: key, Base: "https://api.torbox.app/v1/api"}
}

func (p *TorBox) ID() string   { return "torbox" }
func (p *TorBox) Name() string { return "TorBox" }

type tbEnvelope struct {
	Success bool            `json:"success"`
	Error   flexString      `json:"error"`
	Detail  string          `json:"detail"`
	Data    json.RawMessage `json:"data"`
}

func (p *TorBox) call(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	r, err := p.api.do(ctx, method, p.Base+path, q, body)
	if err != nil {
		return err
	}
	var env tbEnvelope
	if err := p.api.decode(r, &env); err != nil {
		return err
	}
	if !env.Success || r.status >= 400 {
		msg := env.Detail
		if msg == "" {
			msg = string(env.Error)
		}
		return p.api.fail(r.status, msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("TorBox sent a reply this plugin doesn't understand")
		}
	}
	return nil
}

func (p *TorBox) Account(ctx context.Context) (Account, error) {
	var u struct {
		Email            string  `json:"email"`
		Plan             flexInt `json:"plan"`
		PremiumExpiresAt string  `json:"premium_expires_at"`
	}
	if err := p.call(ctx, "GET", "/user/me", nil, nil, &u); err != nil {
		return Account{}, err
	}
	return Account{User: u.Email, Premium: u.Plan > 0, Expires: parseTime(u.PremiumExpiresAt), CanAdd: true, CanDel: true, AddsLink: true}, nil
}

// TorBox's three download kinds share one shape.
type tbKind struct {
	prefix  string // item id prefix
	kind    string
	list    string // list endpoint
	idParam string // requestdl id parameter
	reqdl   string
	control string
	ctrlKey string // json key for the id in control requests
}

var tbKinds = []tbKind{
	{"t", "torrent", "/torrents/mylist", "torrent_id", "/torrents/requestdl", "/torrents/controltorrent", "torrent_id"},
	{"u", "usenet", "/usenet/mylist", "usenet_id", "/usenet/requestdl", "/usenet/controlusenetdownload", "usenet_id"},
	{"w", "web", "/webdl/mylist", "web_id", "/webdl/requestdl", "/webdl/controlwebdownload", "webdl_id"},
}

func tbKindOf(itemID string) (tbKind, string, error) {
	pre, id, ok := strings.Cut(itemID, ":")
	if ok {
		for _, k := range tbKinds {
			if k.prefix == pre {
				return k, id, nil
			}
		}
	}
	return tbKind{}, "", fmt.Errorf("TorBox: unknown item %q", itemID)
}

type tbItem struct {
	ID               flexString `json:"id"`
	Name             string     `json:"name"`
	Size             int64      `json:"size"`
	DownloadState    string     `json:"download_state"`
	Progress         flexFloat  `json:"progress"`
	CreatedAt        string     `json:"created_at"`
	DownloadFinished bool       `json:"download_finished"`
	DownloadPresent  bool       `json:"download_present"`
	Files            []struct {
		ID        flexString `json:"id"`
		Name      string     `json:"name"`
		ShortName string     `json:"short_name"`
		Size      int64      `json:"size"`
	} `json:"files"`
}

func (t tbItem) status() Status {
	s := strings.ToLower(t.DownloadState)
	switch {
	case t.DownloadPresent || t.DownloadFinished && (s == "completed" || s == "cached" || s == "uploading" || strings.HasPrefix(s, "seeding")):
		return StatusReady
	case strings.Contains(s, "error") || strings.Contains(s, "fail") || s == "stalled (no seeds)":
		return StatusError
	case s == "queued" || s == "metadl" || s == "checkingresumedata" || s == "paused" || s == "":
		return StatusQueued
	default:
		return StatusDownloading
	}
}

func (p *TorBox) List(ctx context.Context) ([]Item, error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		out  []Item
		errs []error
	)
	for _, k := range tbKinds {
		wg.Add(1)
		go func(k tbKind) {
			defer wg.Done()
			var items []tbItem
			err := p.call(ctx, "GET", k.list, url.Values{"bypass_cache": {"true"}}, nil, &items)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				// Plans without Usenet answer with an error; only the
				// torrent list failing is fatal.
				if k.kind == "torrent" {
					errs = append(errs, err)
				}
				return
			}
			for _, t := range items {
				videos := 0
				for _, f := range t.Files {
					if IsVideo(f.Name) {
						videos++
					}
				}
				pct := float64(t.Progress) * 100
				if t.status() == StatusReady {
					pct = 100
				}
				out = append(out, Item{
					Service: p.ID(), ID: k.prefix + ":" + string(t.ID), Name: t.Name, Size: t.Size,
					Status: t.status(), Detail: t.DownloadState, Progress: clampPct(pct),
					Added: parseTime(t.CreatedAt), Kind: k.kind, Videos: videos,
				})
			}
		}(k)
	}
	wg.Wait()
	if len(errs) > 0 && len(out) == 0 {
		return nil, errs[0]
	}
	return out, nil
}

func (p *TorBox) Files(ctx context.Context, itemID string) ([]File, error) {
	k, id, err := tbKindOf(itemID)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := p.call(ctx, "GET", k.list, url.Values{"bypass_cache": {"true"}, "id": {id}}, nil, &raw); err != nil {
		return nil, err
	}
	// With id= TorBox answers with one object; accept a list too.
	var t tbItem
	if err := json.Unmarshal(raw, &t); err != nil {
		var all []tbItem
		if json.Unmarshal(raw, &all) != nil {
			return nil, fmt.Errorf("TorBox sent a reply this plugin doesn't understand")
		}
		for _, x := range all {
			if string(x.ID) == id {
				t = x
			}
		}
	}
	files := make([]File, 0, len(t.Files))
	for _, f := range t.Files {
		name := f.Name
		if name == "" {
			name = f.ShortName
		}
		files = append(files, newFile(string(f.ID), name, f.Size, string(f.ID)))
	}
	return files, nil
}

func (p *TorBox) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	k, id, err := tbKindOf(itemID)
	if err != nil {
		return Stream{}, err
	}
	var link string
	q := url.Values{"token": {p.key}, k.idParam: {id}, "file_id": {f.ref}, "redirect": {"false"}}
	if err := p.call(ctx, "GET", k.reqdl, q, nil, &link); err != nil {
		return Stream{}, err
	}
	if link == "" {
		return Stream{}, fmt.Errorf("TorBox didn't return a link for this file")
	}
	return Stream{Filename: f.Name, Size: f.Size, URL: link}, nil
}

func (p *TorBox) Add(ctx context.Context, source string) error {
	if IsMagnet(source) {
		return p.call(ctx, "POST", "/torrents/createtorrent", nil, multipartForm{"magnet": toMagnet(source)}, nil)
	}
	if u, err := url.Parse(source); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("TorBox: paste a magnet link, torrent hash or http(s) link")
	}
	if strings.HasSuffix(strings.ToLower(strings.SplitN(source, "?", 2)[0]), ".nzb") {
		return p.call(ctx, "POST", "/usenet/createusenetdownload", nil, multipartForm{"link": source}, nil)
	}
	return p.call(ctx, "POST", "/webdl/createwebdownload", nil, multipartForm{"link": source}, nil)
}

func (p *TorBox) Delete(ctx context.Context, itemID string) error {
	k, id, err := tbKindOf(itemID)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(id)
	if err != nil {
		return fmt.Errorf("TorBox: bad id")
	}
	return p.call(ctx, "POST", k.control, nil, jsonBody{map[string]any{k.ctrlKey: n, "operation": "delete"}}, nil)
}
