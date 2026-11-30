package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Offcloud is https://offcloud.com (API docs: https://offcloud.com/api).
type Offcloud struct {
	api  *api
	Base string
}

func NewOffcloud(key string, client *http.Client) *Offcloud {
	a := bearer("Offcloud", key, client)
	a.query.Set("key", key)
	return &Offcloud{api: a, Base: "https://offcloud.com/api"}
}

func (p *Offcloud) ID() string   { return "offcloud" }
func (p *Offcloud) Name() string { return "Offcloud" }

func (p *Offcloud) call(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	r, err := p.api.do(ctx, method, p.Base+path, q, body)
	if err != nil {
		return err
	}
	var e struct {
		Error string `json:"error"`
	}
	if len(r.body) > 0 && r.body[0] == '{' {
		_ = json.Unmarshal(r.body, &e)
	}
	if e.Error != "" || r.status >= 400 {
		msg := e.Error
		if msg == "NOAUTH" {
			msg = "the API key is wrong"
		}
		return p.api.fail(r.status, msg)
	}
	if out != nil {
		return p.api.decode(r, out)
	}
	return nil
}

func (p *Offcloud) Account(ctx context.Context) (Account, error) {
	var a struct {
		UserID         flexString `json:"userId"`
		UserID2        flexString `json:"user_id"`
		IsPremium      bool       `json:"is_premium"`
		ExpirationDate string     `json:"expiration_date"`
	}
	if err := p.call(ctx, "GET", "/account/info", nil, nil, &a); err != nil {
		return Account{}, err
	}
	user := string(a.UserID2)
	if user == "" {
		user = string(a.UserID)
	}
	return Account{User: user, Premium: a.IsPremium, Expires: parseTime(a.ExpirationDate), CanAdd: true, AddsLink: true}, nil
}

func (p *Offcloud) List(ctx context.Context) ([]Item, error) {
	var hs []struct {
		RequestID string  `json:"requestId"`
		FileName  string  `json:"fileName"`
		Status    string  `json:"status"`
		CreatedOn string  `json:"createdOn"`
		FileSize  flexInt `json:"fileSize"`
	}
	if err := p.call(ctx, "GET", "/cloud/history", nil, nil, &hs); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(hs))
	for _, h := range hs {
		var st Status
		pct := 0.0
		switch h.Status {
		case "downloaded":
			st, pct = StatusReady, 100
		case "downloading":
			st = StatusDownloading
		case "created", "queued":
			st = StatusQueued
		default:
			st = StatusError
		}
		out = append(out, Item{Service: p.ID(), ID: h.RequestID, Name: h.FileName, Size: int64(h.FileSize), Status: st,
			Detail: h.Status, Progress: pct, Added: parseTime(h.CreatedOn), Kind: "cloud", Videos: -1})
	}
	return out, nil
}

func (p *Offcloud) Files(ctx context.Context, itemID string) ([]File, error) {
	var d struct {
		Files []struct {
			ID   flexString `json:"id"`
			Name string     `json:"name"`
			Size int64      `json:"size"`
			Path string     `json:"path"`
			URL  string     `json:"url"`
		} `json:"files"`
	}
	if err := p.call(ctx, "GET", "/cloud/explore/"+url.PathEscape(itemID), url.Values{"format": {"detailed"}}, nil, &d); err != nil {
		return nil, err
	}
	out := make([]File, 0, len(d.Files))
	for i, f := range d.Files {
		pth := f.Path
		if pth == "" {
			pth = f.Name
		}
		id := string(f.ID)
		if id == "" {
			id = strconv.Itoa(i)
		}
		out = append(out, newFile(id, pth, f.Size, f.URL))
	}
	return out, nil
}

func (p *Offcloud) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	if !strings.HasPrefix(f.ref, "http") {
		return Stream{}, fmt.Errorf("Offcloud didn't return a link for this file")
	}
	return Stream{Filename: f.Name, Size: f.Size, URL: f.ref}, nil
}

func (p *Offcloud) Add(ctx context.Context, source string) error {
	var d struct {
		NotAvailable string `json:"not_available"`
	}
	if err := p.call(ctx, "POST", "/cloud", nil, jsonBody{map[string]string{"url": toMagnet(source)}}, &d); err != nil {
		return err
	}
	if d.NotAvailable != "" {
		return fmt.Errorf("Offcloud: your plan's %s limit is reached", d.NotAvailable)
	}
	return nil
}

func (p *Offcloud) Delete(ctx context.Context, itemID string) error {
	return fmt.Errorf("Offcloud: remove downloads on offcloud.com (%w)", ErrUnsupported)
}
