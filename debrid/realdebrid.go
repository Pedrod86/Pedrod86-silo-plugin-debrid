package debrid

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RealDebrid is https://real-debrid.com (API docs: https://api.real-debrid.com).
type RealDebrid struct {
	api  *api
	Base string
}

func NewRealDebrid(key string, client *http.Client) *RealDebrid {
	return &RealDebrid{api: bearer("Real-Debrid", key, client), Base: "https://api.real-debrid.com/rest/1.0"}
}

func (p *RealDebrid) ID() string   { return "realdebrid" }
func (p *RealDebrid) Name() string { return "Real-Debrid" }

type rdError struct {
	Error     string `json:"error"`
	ErrorCode int    `json:"error_code"`
}

func (p *RealDebrid) call(ctx context.Context, method, path string, q url.Values, body any, out any) (*response, error) {
	r, err := p.api.do(ctx, method, p.Base+path, q, body)
	if err != nil {
		return nil, err
	}
	if r.status >= 400 {
		var e rdError
		_ = p.api.decode(r, &e)
		msg := strings.ReplaceAll(e.Error, "_", " ")
		if r.status == 401 {
			msg = "the API token is wrong or expired"
		}
		return r, p.api.fail(r.status, msg)
	}
	if out != nil {
		return r, p.api.decode(r, out)
	}
	return r, nil
}

func (p *RealDebrid) Account(ctx context.Context) (Account, error) {
	var u struct {
		Username   string `json:"username"`
		Type       string `json:"type"`
		Expiration string `json:"expiration"`
	}
	if _, err := p.call(ctx, "GET", "/user", nil, nil, &u); err != nil {
		return Account{}, err
	}
	return Account{User: u.Username, Premium: u.Type == "premium", Expires: parseTime(u.Expiration), CanAdd: true, CanDel: true}, nil
}

type rdTorrent struct {
	ID       string    `json:"id"`
	Filename string    `json:"filename"`
	Bytes    int64     `json:"bytes"`
	Progress flexFloat `json:"progress"`
	Status   string    `json:"status"`
	Added    string    `json:"added"`
	Links    []string  `json:"links"`
	Files    []struct {
		ID       flexString `json:"id"`
		Path     string     `json:"path"`
		Bytes    int64      `json:"bytes"`
		Selected flexInt    `json:"selected"`
	} `json:"files"`
}

func rdStatus(s string) Status {
	switch s {
	case "downloaded":
		return StatusReady
	case "downloading", "compressing", "uploading":
		return StatusDownloading
	case "queued", "magnet_conversion", "waiting_files_selection":
		return StatusQueued
	default: // magnet_error, error, virus, dead
		return StatusError
	}
}

func (p *RealDebrid) List(ctx context.Context) ([]Item, error) {
	var out []Item
	for page := 1; page <= 20; page++ {
		var ts []rdTorrent
		r, err := p.call(ctx, "GET", "/torrents", url.Values{"limit": {"500"}, "page": {strconv.Itoa(page)}}, nil, &ts)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			out = append(out, Item{
				Service: p.ID(), ID: t.ID, Name: t.Filename, Size: t.Bytes, Status: rdStatus(t.Status),
				Detail: strings.ReplaceAll(t.Status, "_", " "), Progress: clampPct(float64(t.Progress)),
				Added: parseTime(t.Added), Kind: "torrent", Videos: -1,
			})
		}
		total, _ := strconv.Atoi(r.header.Get("X-Total-Count"))
		if len(ts) < 500 || (total > 0 && len(out) >= total) {
			break
		}
	}
	return out, nil
}

func (p *RealDebrid) info(ctx context.Context, id string) (rdTorrent, error) {
	var t rdTorrent
	_, err := p.call(ctx, "GET", "/torrents/info/"+url.PathEscape(id), nil, nil, &t)
	return t, err
}

func (p *RealDebrid) Files(ctx context.Context, itemID string) ([]File, error) {
	t, err := p.info(ctx, itemID)
	if err != nil {
		return nil, err
	}
	// Links line up, in order, with the selected files.
	var files []File
	i := 0
	for _, f := range t.Files {
		if f.Selected != 1 {
			continue
		}
		ref := ""
		if i < len(t.Links) {
			ref = t.Links[i]
		}
		i++
		files = append(files, newFile(string(f.ID), f.Path, f.Bytes, ref))
	}
	// RAR'd releases come back as one link for many files.
	if len(t.Links) == 1 && len(files) > 1 {
		files = []File{newFile("0", t.Filename, t.Bytes, t.Links[0])}
	}
	return files, nil
}

func (p *RealDebrid) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	if f.ref == "" {
		return Stream{}, fmt.Errorf("Real-Debrid hasn't made a link for this file yet; wait until the torrent shows as ready")
	}
	var u struct {
		ID         string     `json:"id"`
		Filename   string     `json:"filename"`
		Filesize   int64      `json:"filesize"`
		Download   string     `json:"download"`
		Streamable flexInt    `json:"streamable"`
		MimeType   flexString `json:"mimeType"`
	}
	if _, err := p.call(ctx, "POST", "/unrestrict/link", nil, form{"link": {f.ref}}, &u); err != nil {
		return Stream{}, err
	}
	s := Stream{Filename: u.Filename, Size: u.Filesize, URL: u.Download}
	if u.Streamable == 1 && u.ID != "" {
		// Transcoded versions browsers can play (MKV/HEVC/AC3 often can't).
		var tc map[string]map[string]string
		if _, err := p.call(ctx, "GET", "/streaming/transcode/"+url.PathEscape(u.ID), nil, nil, &tc); err == nil {
			for _, k := range []string{"liveMP4", "h264WebM"} {
				if v := tc[k]["full"]; strings.HasPrefix(v, "http") {
					s.Browser = v
					break
				}
			}
			if v := tc["apple"]["full"]; strings.HasPrefix(v, "http") {
				s.HLS = v
			}
		}
	}
	return s, nil
}

func (p *RealDebrid) Add(ctx context.Context, source string) error {
	if !IsMagnet(source) {
		return fmt.Errorf("Real-Debrid: paste a magnet link or torrent hash")
	}
	var added struct {
		ID string `json:"id"`
	}
	if _, err := p.call(ctx, "POST", "/torrents/addMagnet", nil, form{"magnet": {toMagnet(source)}}, &added); err != nil {
		return err
	}
	// Real-Debrid waits for a file selection before it starts. Select
	// everything once the magnet has been converted.
	deadline := time.Now().Add(12 * time.Second)
	for {
		t, err := p.info(ctx, added.ID)
		if err == nil && t.Status == "waiting_files_selection" {
			_, err = p.call(ctx, "POST", "/torrents/selectFiles/"+url.PathEscape(added.ID), nil, form{"files": {"all"}}, nil)
			return err
		}
		if err == nil && t.Status != "magnet_conversion" && t.Status != "queued" {
			return nil // already selected (cached) or failed; the list shows which
		}
		if time.Now().After(deadline) {
			return nil // still converting; it will show as queued and can be retried
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (p *RealDebrid) Delete(ctx context.Context, itemID string) error {
	_, err := p.call(ctx, "DELETE", "/torrents/delete/"+url.PathEscape(itemID), nil, nil, nil)
	return err
}
