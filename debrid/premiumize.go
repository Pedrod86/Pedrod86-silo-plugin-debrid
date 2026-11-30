package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Premiumize is https://www.premiumize.me (API docs: https://app.swaggerhub.com/apis-docs/premiumize.me/api).
//
// Finished transfers move into the cloud drive, so the list shows running
// transfers plus the cloud drive grouped by top-level folder.
type Premiumize struct {
	api  *api
	Base string
}

func NewPremiumize(key string, client *http.Client) *Premiumize {
	a := newAPI("Premiumize", client, key)
	a.query.Set("apikey", key)
	return &Premiumize{api: a, Base: "https://www.premiumize.me/api"}
}

func (p *Premiumize) ID() string   { return "premiumize" }
func (p *Premiumize) Name() string { return "Premiumize" }

func (p *Premiumize) call(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	r, err := p.api.do(ctx, method, p.Base+path, q, body)
	if err != nil {
		return err
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := p.api.decode(r, &env); err != nil {
		return err
	}
	if env.Status != "success" || r.status >= 400 {
		return p.api.fail(r.status, env.Message)
	}
	if out != nil {
		if err := json.Unmarshal(r.body, out); err != nil {
			return fmt.Errorf("Premiumize sent a reply this plugin doesn't understand")
		}
	}
	return nil
}

func (p *Premiumize) Account(ctx context.Context) (Account, error) {
	var a struct {
		CustomerID   flexString `json:"customer_id"`
		PremiumUntil flexInt    `json:"premium_until"`
	}
	if err := p.call(ctx, "GET", "/account/info", nil, nil, &a); err != nil {
		return Account{}, err
	}
	exp := unixTime(int64(a.PremiumUntil))
	return Account{User: "Customer " + string(a.CustomerID), Premium: !exp.IsZero(), Expires: exp, CanAdd: true, CanDel: true, AddsLink: true}, nil
}

type pmFile struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	CreatedAt flexInt `json:"created_at"`
	Path      string  `json:"path"`
}

func (p *Premiumize) cloud(ctx context.Context) ([]pmFile, error) {
	var d struct {
		Files []pmFile `json:"files"`
	}
	err := p.call(ctx, "GET", "/item/listall", nil, nil, &d)
	return d.Files, err
}

// pmGroup is the top-level folder (or the file itself) of a cloud path.
func pmGroup(f pmFile) string {
	pth := strings.Trim(f.Path, "/")
	if pth == "" {
		pth = f.Name
	}
	top, _, _ := strings.Cut(pth, "/")
	return top
}

func (p *Premiumize) List(ctx context.Context) ([]Item, error) {
	var tr struct {
		Transfers []struct {
			ID       string    `json:"id"`
			Name     string    `json:"name"`
			Message  string    `json:"message"`
			Status   string    `json:"status"`
			Progress flexFloat `json:"progress"`
		} `json:"transfers"`
	}
	if err := p.call(ctx, "GET", "/transfer/list", nil, nil, &tr); err != nil {
		return nil, err
	}
	var out []Item
	for _, t := range tr.Transfers {
		var st Status
		switch t.Status {
		case "finished", "seeding":
			continue // these are in the cloud drive below
		case "running":
			st = StatusDownloading
		case "queued", "waiting":
			st = StatusQueued
		default:
			st = StatusError
		}
		detail := t.Status
		if t.Message != "" {
			detail = t.Message
		}
		out = append(out, Item{Service: p.ID(), ID: "t:" + t.ID, Name: t.Name, Status: st, Detail: detail,
			Progress: clampPct(float64(t.Progress) * 100), Kind: "torrent", Videos: -1})
	}

	files, err := p.cloud(ctx)
	if err != nil {
		return nil, err
	}
	groups := map[string]*Item{}
	for _, f := range files {
		g := pmGroup(f)
		it := groups[g]
		if it == nil {
			it = &Item{Service: p.ID(), ID: "c:" + g, Name: g, Status: StatusReady, Detail: "in cloud", Progress: 100, Kind: "cloud"}
			groups[g] = it
		}
		it.Size += f.Size
		if t := unixTime(int64(f.CreatedAt)); t.After(it.Added) {
			it.Added = t
		}
		if IsVideo(f.Name) {
			it.Videos++
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, *groups[k])
	}
	return out, nil
}

func (p *Premiumize) Files(ctx context.Context, itemID string) ([]File, error) {
	kind, name, _ := strings.Cut(itemID, ":")
	if kind != "c" {
		return nil, nil // a running transfer has no files yet
	}
	files, err := p.cloud(ctx)
	if err != nil {
		return nil, err
	}
	var out []File
	for _, f := range files {
		if pmGroup(f) != name {
			continue
		}
		pth := f.Path
		if pth == "" {
			pth = f.Name
		}
		out = append(out, newFile(f.ID, pth, f.Size, f.ID))
	}
	return out, nil
}

func (p *Premiumize) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	var d struct {
		Name       string `json:"name"`
		Size       int64  `json:"size"`
		Link       string `json:"link"`
		StreamLink string `json:"stream_link"`
	}
	if err := p.call(ctx, "GET", "/item/details", url.Values{"id": {f.ref}}, nil, &d); err != nil {
		return Stream{}, err
	}
	if d.Link == "" {
		return Stream{}, fmt.Errorf("Premiumize didn't return a link for this file")
	}
	s := Stream{Filename: d.Name, Size: d.Size, URL: d.Link}
	if strings.HasPrefix(d.StreamLink, "http") {
		s.Browser = d.StreamLink // transcoded MP4
	}
	return s, nil
}

func (p *Premiumize) Add(ctx context.Context, source string) error {
	return p.call(ctx, "POST", "/transfer/create", nil, form{"src": {toMagnet(source)}}, nil)
}

func (p *Premiumize) Delete(ctx context.Context, itemID string) error {
	kind, id, _ := strings.Cut(itemID, ":")
	if kind == "t" {
		return p.call(ctx, "POST", "/transfer/delete", nil, form{"id": {id}}, nil)
	}
	files, err := p.Files(ctx, itemID)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := p.call(ctx, "POST", "/item/delete", nil, form{"id": {f.ref}}, nil); err != nil {
			return err
		}
	}
	return nil
}
