// Package debrid talks to debrid services (Real-Debrid, AllDebrid, TorBox,
// Premiumize, Debrid-Link and Offcloud) through one small interface, so the
// web page can list, play, add and remove downloads from every account the
// same way.
package debrid

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"
)

// Status is the normalised state of a download.
type Status string

const (
	StatusReady       Status = "ready"       // files can be streamed
	StatusDownloading Status = "downloading" // being fetched by the service
	StatusQueued      Status = "queued"      // waiting to start
	StatusError       Status = "error"       // failed or dead
)

// Item is one torrent, Usenet job, web download or cloud folder.
type Item struct {
	Service  string    `json:"service"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	Status   Status    `json:"status"`
	Detail   string    `json:"detail,omitempty"` // the service's own status text
	Progress float64   `json:"progress"`         // 0..100
	Added    time.Time `json:"added,omitempty"`
	Kind     string    `json:"kind"`   // torrent | usenet | web | cloud
	Videos   int       `json:"videos"` // video files, when known from the list (-1 = unknown)
}

// File is one file inside an Item.
type File struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Video bool   `json:"video"`

	// ref is whatever the provider needs to make a playable link
	// (a hoster link, a file id, a direct URL). It never leaves the server.
	ref string
}

// Stream is a playable link for one file.
type Stream struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	// URL is the original file on the service's CDN.
	URL string `json:"url"`
	// Browser is a transcoded MP4/WebM the browser can always play, when the
	// service offers one (Real-Debrid, Premiumize).
	Browser string `json:"browser,omitempty"`
	// HLS is an HLS (.m3u8) version, when offered.
	HLS string `json:"hls,omitempty"`
}

// Account is the state of one connected account.
type Account struct {
	Service  string    `json:"service"`
	Name     string    `json:"name"`
	User     string    `json:"user,omitempty"`
	Premium  bool      `json:"premium"`
	Expires  time.Time `json:"expires,omitempty"`
	Error    string    `json:"error,omitempty"`
	CanAdd   bool      `json:"can_add"`
	CanDel   bool      `json:"can_delete"`
	AddsLink bool      `json:"adds_links"` // accepts hoster/web links as well as magnets
}

// Provider is one debrid service.
type Provider interface {
	ID() string
	Name() string
	Account(ctx context.Context) (Account, error)
	List(ctx context.Context) ([]Item, error)
	Files(ctx context.Context, itemID string) ([]File, error)
	Resolve(ctx context.Context, itemID string, f File) (Stream, error)
	Add(ctx context.Context, source string) error
	Delete(ctx context.Context, itemID string) error
}

// ErrUnsupported is returned by providers for actions their API can't do.
var ErrUnsupported = errors.New("not supported by this service")

var videoExt = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".wmv": true,
	".webm": true, ".ts": true, ".m2ts": true, ".mts": true, ".mpg": true, ".mpeg": true,
	".flv": true, ".ogv": true, ".3gp": true, ".vob": true, ".divx": true, ".iso": false,
}

// IsVideo reports whether a file name looks like a video. Samples are not
// counted as videos.
func IsVideo(name string) bool {
	n := strings.ToLower(name)
	if !videoExt[path.Ext(n)] {
		return false
	}
	base := path.Base(strings.ReplaceAll(n, "\\", "/"))
	if strings.Contains(base, "sample") && !strings.Contains(base, "samples") {
		return false
	}
	return true
}

func newFile(id, p string, size int64, ref string) File {
	p = strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/")
	return File{ID: id, Name: path.Base(p), Path: p, Size: size, Video: IsVideo(p), ref: ref}
}

// IsMagnet reports whether s is a magnet link or a bare info hash.
func IsMagnet(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(s), "magnet:?") {
		return true
	}
	return isHash(s)
}

func isHash(s string) bool {
	if len(s) != 40 && len(s) != 32 {
		return false
	}
	for _, r := range strings.ToLower(s) {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

// toMagnet turns a bare info hash into a magnet link.
func toMagnet(s string) string {
	s = strings.TrimSpace(s)
	if isHash(s) {
		return "magnet:?xt=urn:btih:" + s
	}
	return s
}
