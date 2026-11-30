package debrid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// AllDebrid is https://alldebrid.com (API docs: https://docs.alldebrid.com).
type AllDebrid struct {
	api  *api
	Base string
}

func NewAllDebrid(key string, client *http.Client) *AllDebrid {
	a := bearer("AllDebrid", key, client)
	a.query.Set("agent", "silo-debrid-hub")
	return &AllDebrid{api: a, Base: "https://api.alldebrid.com"}
}

func (p *AllDebrid) ID() string   { return "alldebrid" }
func (p *AllDebrid) Name() string { return "AllDebrid" }

type adEnvelope struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
	Error  *adErr          `json:"error"`
}

type adErr struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *AllDebrid) call(ctx context.Context, method, path string, body any, out any) error {
	r, err := p.api.do(ctx, method, p.Base+path, nil, body)
	if err != nil {
		return err
	}
	var env adEnvelope
	if err := p.api.decode(r, &env); err != nil {
		return err
	}
	if env.Status != "success" {
		msg := ""
		if env.Error != nil {
			msg = env.Error.Message
			if msg == "" {
				msg = env.Error.Code
			}
		}
		return p.api.fail(r.status, msg)
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("AllDebrid sent a reply this plugin doesn't understand")
		}
	}
	return nil
}

func (p *AllDebrid) Account(ctx context.Context) (Account, error) {
	var d struct {
		User struct {
			Username     string  `json:"username"`
			IsPremium    bool    `json:"isPremium"`
			PremiumUntil flexInt `json:"premiumUntil"`
		} `json:"user"`
	}
	if err := p.call(ctx, "GET", "/v4/user", nil, &d); err != nil {
		return Account{}, err
	}
	return Account{User: d.User.Username, Premium: d.User.IsPremium, Expires: unixTime(int64(d.User.PremiumUntil)), CanAdd: true, CanDel: true}, nil
}

type adMagnet struct {
	ID             flexString `json:"id"`
	Filename       string     `json:"filename"`
	Size           int64      `json:"size"`
	Status         string     `json:"status"`
	StatusCode     int        `json:"statusCode"`
	Downloaded     int64      `json:"downloaded"`
	UploadDate     flexInt    `json:"uploadDate"`
	CompletionDate flexInt    `json:"completionDate"`
}

func adStatus(code int) Status {
	switch {
	case code == 4:
		return StatusReady
	case code == 0:
		return StatusQueued
	case code >= 1 && code <= 3:
		return StatusDownloading
	default:
		return StatusError
	}
}

func (p *AllDebrid) List(ctx context.Context) ([]Item, error) {
	var d struct {
		Magnets json.RawMessage `json:"magnets"`
	}
	if err := p.call(ctx, "POST", "/v4.1/magnet/status", form{}, &d); err != nil {
		return nil, err
	}
	// magnets is an array, but has been an object keyed by id in the past.
	var ms []adMagnet
	if err := json.Unmarshal(d.Magnets, &ms); err != nil {
		var byID map[string]adMagnet
		if json.Unmarshal(d.Magnets, &byID) == nil {
			for _, m := range byID {
				ms = append(ms, m)
			}
		}
	}
	out := make([]Item, 0, len(ms))
	for _, m := range ms {
		st := adStatus(m.StatusCode)
		pct := 0.0
		if st == StatusReady {
			pct = 100
		} else if m.Size > 0 {
			pct = float64(m.Downloaded) * 100 / float64(m.Size)
		}
		out = append(out, Item{
			Service: p.ID(), ID: string(m.ID), Name: m.Filename, Size: m.Size, Status: st, Detail: m.Status,
			Progress: clampPct(pct), Added: unixTime(int64(m.UploadDate)), Kind: "torrent", Videos: -1,
		})
	}
	return out, nil
}

// adNode is one entry of AllDebrid's file tree: a folder (n + e) or a
// file (n + s + l).
type adNode struct {
	N string   `json:"n"`
	S int64    `json:"s"`
	L string   `json:"l"`
	E []adNode `json:"e"`
}

func flattenAD(nodes []adNode, prefix string, out *[]File) {
	for _, n := range nodes {
		p := n.N
		if prefix != "" {
			p = prefix + "/" + n.N
		}
		if len(n.E) > 0 {
			flattenAD(n.E, p, out)
			continue
		}
		if n.L != "" {
			*out = append(*out, newFile(strconv.Itoa(len(*out)), p, n.S, n.L))
		}
	}
}

func (p *AllDebrid) Files(ctx context.Context, itemID string) ([]File, error) {
	var d struct {
		Magnets []struct {
			ID    flexString `json:"id"`
			Files []adNode   `json:"files"`
			Error *adErr     `json:"error"`
		} `json:"magnets"`
	}
	if err := p.call(ctx, "POST", "/v4/magnet/files", form{"id[]": {itemID}}, &d); err != nil {
		return nil, err
	}
	var files []File
	for _, m := range d.Magnets {
		if m.Error != nil {
			return nil, p.api.fail(0, m.Error.Message)
		}
		flattenAD(m.Files, "", &files)
	}
	return files, nil
}

func (p *AllDebrid) Resolve(ctx context.Context, itemID string, f File) (Stream, error) {
	var d struct {
		Link     string     `json:"link"`
		Filename string     `json:"filename"`
		Filesize int64      `json:"filesize"`
		Delayed  flexString `json:"delayed"`
	}
	if err := p.call(ctx, "POST", "/v4/link/unlock", form{"link": {f.ref}}, &d); err != nil {
		return Stream{}, err
	}
	if d.Link == "" && d.Delayed != "" && d.Delayed != "0" {
		// The link is being generated; AllDebrid asks for polls 5s apart.
		deadline := time.Now().Add(40 * time.Second)
		for d.Link == "" && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return Stream{}, ctx.Err()
			case <-time.After(5 * time.Second):
			}
			var dl struct {
				Status int    `json:"status"`
				Link   string `json:"link"`
			}
			if err := p.call(ctx, "POST", "/v4/link/delayed", form{"id": {string(d.Delayed)}}, &dl); err != nil {
				return Stream{}, err
			}
			if dl.Status == 3 {
				return Stream{}, fmt.Errorf("AllDebrid couldn't generate this link")
			}
			d.Link = dl.Link
		}
	}
	if d.Link == "" {
		return Stream{}, fmt.Errorf("AllDebrid is still preparing this link, try again in a minute")
	}
	name := d.Filename
	if name == "" {
		name = f.Name
	}
	size := d.Filesize
	if size == 0 {
		size = f.Size
	}
	return Stream{Filename: name, Size: size, URL: d.Link}, nil
}

func (p *AllDebrid) Add(ctx context.Context, source string) error {
	if !IsMagnet(source) {
		return fmt.Errorf("AllDebrid: paste a magnet link or torrent hash")
	}
	var d struct {
		Magnets []struct {
			Error *adErr `json:"error"`
		} `json:"magnets"`
	}
	if err := p.call(ctx, "POST", "/v4/magnet/upload", form{"magnets[]": {toMagnet(source)}}, &d); err != nil {
		return err
	}
	for _, m := range d.Magnets {
		if m.Error != nil {
			return p.api.fail(0, m.Error.Message)
		}
	}
	return nil
}

func (p *AllDebrid) Delete(ctx context.Context, itemID string) error {
	return p.call(ctx, "POST", "/v4/magnet/delete", form{"id": {itemID}}, nil)
}
