package debrid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Keys holds the API key for each service. Empty keys are skipped.
type Keys struct {
	RealDebrid, AllDebrid, TorBox, Premiumize, DebridLink, Offcloud string
}

// Order is the display order of the services.
var Order = []string{"realdebrid", "alldebrid", "torbox", "premiumize", "debridlink", "offcloud"}

// Hub fans requests out to every configured provider and caches results
// briefly, so a page refresh or a playlist doesn't hammer the APIs.
type Hub struct {
	providers map[string]Provider
	now       func() time.Time

	mu       sync.Mutex
	lists    map[string]listEntry
	files    map[string]filesEntry
	streams  map[string]streamEntry
	accounts map[string]accountEntry
}

type listEntry struct {
	items []Item
	err   error
	at    time.Time
}
type filesEntry struct {
	files []File
	at    time.Time
}
type streamEntry struct {
	s  Stream
	at time.Time
}
type accountEntry struct {
	a  Account
	at time.Time
}

const (
	listTTL    = 20 * time.Second
	filesTTL   = 2 * time.Minute
	streamTTL  = 30 * time.Minute // debrid links last hours; refresh well before
	accountTTL = 5 * time.Minute
)

// NewHub builds providers for every key that is set.
func NewHub(k Keys, client *http.Client) *Hub {
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	h := newHub()
	add := func(key string, mk func(string, *http.Client) Provider) {
		if key = strings.TrimSpace(key); key != "" {
			p := mk(key, client)
			h.providers[p.ID()] = p
		}
	}
	add(k.RealDebrid, func(s string, c *http.Client) Provider { return NewRealDebrid(s, c) })
	add(k.AllDebrid, func(s string, c *http.Client) Provider { return NewAllDebrid(s, c) })
	add(k.TorBox, func(s string, c *http.Client) Provider { return NewTorBox(s, c) })
	add(k.Premiumize, func(s string, c *http.Client) Provider { return NewPremiumize(s, c) })
	add(k.DebridLink, func(s string, c *http.Client) Provider { return NewDebridLink(s, c) })
	add(k.Offcloud, func(s string, c *http.Client) Provider { return NewOffcloud(s, c) })
	return h
}

// NewHubWith uses the given providers (for tests).
func NewHubWith(ps ...Provider) *Hub {
	h := newHub()
	for _, p := range ps {
		h.providers[p.ID()] = p
	}
	return h
}

func newHub() *Hub {
	return &Hub{
		providers: map[string]Provider{}, now: time.Now,
		lists: map[string]listEntry{}, files: map[string]filesEntry{},
		streams: map[string]streamEntry{}, accounts: map[string]accountEntry{},
	}
}

// Services lists the configured services in display order.
func (h *Hub) Services() []Provider {
	var out []Provider
	for _, id := range Order {
		if p, ok := h.providers[id]; ok {
			out = append(out, p)
		}
	}
	for id, p := range h.providers { // test providers with other ids
		if !contains(Order, id) {
			out = append(out, p)
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (h *Hub) provider(id string) (Provider, error) {
	if p, ok := h.providers[id]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("%s isn't connected; add its API key in the plugin settings", id)
}

// Accounts returns every configured account, with errors filled in rather
// than returned.
func (h *Hub) Accounts(ctx context.Context) []Account {
	ps := h.Services()
	out := make([]Account, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		wg.Add(1)
		go func(i int, p Provider) {
			defer wg.Done()
			h.mu.Lock()
			e, ok := h.accounts[p.ID()]
			h.mu.Unlock()
			if ok && h.now().Sub(e.at) < accountTTL {
				out[i] = e.a
				return
			}
			a, err := p.Account(ctx)
			a.Service, a.Name = p.ID(), p.Name()
			if err != nil {
				a.Error = err.Error()
			} else {
				h.mu.Lock()
				h.accounts[p.ID()] = accountEntry{a: a, at: h.now()}
				h.mu.Unlock()
			}
			out[i] = a
		}(i, p)
	}
	wg.Wait()
	return out
}

// ServiceResult is one service's list, or the error it gave.
type ServiceResult struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	Items   []Item `json:"items"`
	Error   string `json:"error,omitempty"`
}

// List returns every service's downloads, newest first. A failing service
// reports its error without hiding the others.
func (h *Hub) List(ctx context.Context, only string, fresh bool) []ServiceResult {
	var ps []Provider
	for _, p := range h.Services() {
		if only == "" || only == p.ID() {
			ps = append(ps, p)
		}
	}
	out := make([]ServiceResult, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		wg.Add(1)
		go func(i int, p Provider) {
			defer wg.Done()
			items, err := h.list(ctx, p, fresh)
			r := ServiceResult{Service: p.ID(), Name: p.Name(), Items: items}
			if r.Items == nil {
				r.Items = []Item{}
			}
			if err != nil {
				r.Error = err.Error()
			}
			out[i] = r
		}(i, p)
	}
	wg.Wait()
	return out
}

func (h *Hub) list(ctx context.Context, p Provider, fresh bool) ([]Item, error) {
	h.mu.Lock()
	e, ok := h.lists[p.ID()]
	h.mu.Unlock()
	if ok && !fresh && h.now().Sub(e.at) < listTTL {
		return e.items, e.err
	}
	items, err := p.List(ctx)
	sort.SliceStable(items, func(a, b int) bool { return items[a].Added.After(items[b].Added) })
	if errors.Is(err, context.Canceled) {
		return items, err
	}
	h.mu.Lock()
	h.lists[p.ID()] = listEntry{items: items, err: err, at: h.now()}
	h.mu.Unlock()
	return items, err
}

// Files lists an item's files, videos first then by path.
func (h *Hub) Files(ctx context.Context, service, itemID string) ([]File, error) {
	p, err := h.provider(service)
	if err != nil {
		return nil, err
	}
	key := service + "\x00" + itemID
	h.mu.Lock()
	e, ok := h.files[key]
	h.mu.Unlock()
	if ok && h.now().Sub(e.at) < filesTTL {
		return e.files, nil
	}
	files, err := p.Files(ctx, itemID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(files, func(a, b int) bool {
		if files[a].Video != files[b].Video {
			return files[a].Video
		}
		return naturalLess(files[a].Path, files[b].Path)
	})
	if files == nil {
		files = []File{}
	}
	h.mu.Lock()
	h.files[key] = filesEntry{files: files, at: h.now()}
	h.mu.Unlock()
	return files, nil
}

// Stream makes a playable link for one file.
func (h *Hub) Stream(ctx context.Context, service, itemID, fileID string) (Stream, error) {
	p, err := h.provider(service)
	if err != nil {
		return Stream{}, err
	}
	key := service + "\x00" + itemID + "\x00" + fileID
	h.mu.Lock()
	e, ok := h.streams[key]
	h.mu.Unlock()
	if ok && h.now().Sub(e.at) < streamTTL {
		return e.s, nil
	}
	files, err := h.Files(ctx, service, itemID)
	if err != nil {
		return Stream{}, err
	}
	for _, f := range files {
		if f.ID != fileID {
			continue
		}
		s, err := p.Resolve(ctx, itemID, f)
		if err != nil {
			return Stream{}, err
		}
		if s.Filename == "" {
			s.Filename = f.Name
		}
		if s.Size == 0 {
			s.Size = f.Size
		}
		h.mu.Lock()
		h.streams[key] = streamEntry{s: s, at: h.now()}
		h.mu.Unlock()
		return s, nil
	}
	return Stream{}, fmt.Errorf("that file isn't in this download any more")
}

// Add sends a magnet, hash or link to a service.
func (h *Hub) Add(ctx context.Context, service, source string) error {
	p, err := h.provider(service)
	if err != nil {
		return err
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return fmt.Errorf("paste a magnet link first")
	}
	if err := p.Add(ctx, source); err != nil {
		return err
	}
	h.forget(service, "")
	return nil
}

// Delete removes an item from a service.
func (h *Hub) Delete(ctx context.Context, service, itemID string) error {
	p, err := h.provider(service)
	if err != nil {
		return err
	}
	if err := p.Delete(ctx, itemID); err != nil {
		return err
	}
	h.forget(service, itemID)
	return nil
}

func (h *Hub) forget(service, itemID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.lists, service)
	if itemID != "" {
		prefix := service + "\x00" + itemID + "\x00"
		delete(h.files, service+"\x00"+itemID)
		for k := range h.streams {
			if strings.HasPrefix(k, prefix) {
				delete(h.streams, k)
			}
		}
	}
}

// naturalLess sorts "Episode 2" before "Episode 10".
func naturalLess(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	for a != "" && b != "" {
		ca, cb := a[0], b[0]
		if isDigit(ca) && isDigit(cb) {
			na, ra := takeDigits(a)
			nb, rb := takeDigits(b)
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			a, b = ra, rb
			continue
		}
		if ca != cb {
			return ca < cb
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func takeDigits(s string) (string, string) {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	n := strings.TrimLeft(s[:i], "0")
	return n, s[i:]
}
