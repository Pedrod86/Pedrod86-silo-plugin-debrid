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

// DebridLink is https://debrid-link.com (API docs: https://debrid-link.com/api_doc/v2).
type DebridLink struct {
	api  *api
	Base string
}

func NewDebridLink(key string, client *http.Client) *DebridLink {
	return &DebridLink{api: bearer("Debrid-Link", key, client), Base: "https://debrid-link.com/api/v2"}
}

func (p *DebridLink) ID() string   { return "debridlink" }
func (p *DebridLink) Name() string { return "Debrid-Link" }

type dlEnvelope struct {
	Success    bool            `json:"success"`
	Value      json.RawMessage `json:"value"`
	Error      string          `json:"error"`
	ErrorDesc  string          `json:"error_description"`
	Pagination struct {
		Pages int `json:"pages"`
		Next  int `json:"next"`
	} `json:"pagination"`
}

func (p *DebridLink) call(ctx context.Context, method, path string, q url.Values, body any, out any) (dlEnvelope, error) {
	var env dlEnvelope
	r, err := p.api.do(ctx, method, p.Base+path, q, body)
	if err != nil {
		return env, err
	}
	if err := p.api.decode(r, &env); err != nil {
		return env, err
	}
	if !env.Success || r.status >= 400 {
		msg := env.ErrorDesc
		if msg == "" {
			msg = strings.ReplaceAll(env.Error, "_", " ")
		}
		return env, p.api.fail(r.status, msg)
	}
	if out != nil && len(env.Value) > 0 {
		if err := json.Unmarshal(env.Value, out); err != nil {
			return env, fmt.Errorf("Debrid-Link sent a reply this plugin doesn't understand")
		}
	}
	return env, nil
}

func (p *DebridLink) Account(ctx context.Context) (Account, error) {
	var a struct {
		Username    string  `json:"username"`
		AccountType flexInt `json:"accountType"`
		PremiumLeft flexInt `json:"premiumLeft"`
	}
	if _, err := p.call(ctx, "GET", "/account/infos", nil, nil, &a); err != nil {
		return Account{}, err
	}
	return Account{User: a.Username, Premium: a.AccountType > 0 || a.PremiumLeft > 0, CanAdd: true, CanDel: true}, nil
}

type dlTorrent struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	TotalSize       int64     `json:"totalSize"`
	DownloadPercent flexFloat `json:"downloadPercent"`
	Created         flexInt   `json:"created"`
	Error           flexInt   `json:"error"`
	ErrorString     string    `json:"errorString"`
	Status          flexInt   `json:"status"`
	Wait            bool      `json:"wait"`
	Files           []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Size        int64  `json:"size"`
		DownloadURL string `json:"downloadUrl"`
	} `json:"files"`
}

func (p *DebridLink) seedbox(ctx context.Context, q url.Values) ([]dlTorrent, error) {
	var out []dlTorrent
	page := 0
	for i := 0; i < 40; i++ {
		qq := url.Values{"perPage": {"50"}, "page": {strconv.Itoa(page)}}
		for k, v := range q {
			qq[k] = v
		}
		var ts []dlTorrent
		env, err := p.call(ctx, "GET", "/seedbox/list", qq, nil, &ts)
		if err != nil {
			return nil, err
		}
		out = append(out, ts...)
		if len(ts) == 0 || env.Pagination.Next <= page {
			break
		}
		page = env.Pagination.Next
	}
	return out, nil
}

func (t dlTorrent) status() (Status, string) {
	switch {
	case t.Error != 0:
		return StatusError, t.ErrorString
	case float64(t.DownloadPercent) >= 100:
		return StatusReady, "downloaded"
	case t.Wait || float64(t.DownloadPercent) == 0:
		return StatusQueued, "waiting"
	default:
		return StatusDownloading, "downloading"
	}
}

func (p *DebridLink) List(ctx context.Context) ([]Item, error) {
	ts, err := p.seedbox(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(ts))
	for _, t := range ts {
		st, detail := t.status()
		videos := 0
		for _, f := range t.Files {
			if IsVideo(f.Name) {
				videos++
			}
		}
		out = append(out, Item{Service: p.ID(), ID: t.ID, Name: t.Name, Size: t.TotalSize, Status: st, Detail: detail,
			Progress: clampPct(float64(t.DownloadPercent)), Added: unixTime(int64(t.Created)), Kind: "torrent", Videos: videos})
	}
	return out, nil
}

func (p *DebridLink) Files(ctx context.Context, itemID string) ([]File, error) {
	ts, err := p.seedbox(ctx, url.Values{"ids": {itemID}})
	if err != nil {
		return nil, err
	}
	var out []File
	for _, t := range ts {
		if t.ID != itemID {
			continue
		}
		for _, f := range t.Files {
			out = append(out, newFile(f.ID, f.Name, f.Size, f.DownloadURL))
		}
	}
	return out, nil
}

func (p *DebridLink) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	if f.ref == "" {
		return Stream{}, fmt.Errorf("Debrid-Link hasn't finished this file yet")
	}
	return Stream{Filename: f.Name, Size: f.Size, URL: f.ref}, nil
}

func (p *DebridLink) Add(ctx context.Context, source string) error {
	if !IsMagnet(source) && !strings.HasPrefix(source, "http") {
		return fmt.Errorf("Debrid-Link: paste a magnet link, torrent hash or .torrent URL")
	}
	_, err := p.call(ctx, "POST", "/seedbox/add", nil, form{"url": {toMagnet(source)}, "async": {"true"}}, nil)
	return err
}

func (p *DebridLink) Delete(ctx context.Context, itemID string) error {
	_, err := p.call(ctx, "DELETE", "/seedbox/"+url.PathEscape(itemID)+"/remove", nil, nil, nil)
	return err
}
