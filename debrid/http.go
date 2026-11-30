package debrid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const userAgent = "SiloDebridHub/1.0 (+https://github.com/Pedrod86)"

// maxBody caps every upstream response.
const maxBody = 32 << 20

// api is a tiny HTTP helper shared by the providers. Errors never contain
// request URLs, because some services take the API key in the query string.
type api struct {
	name   string
	client *http.Client
	header http.Header // added to every request (Authorization etc.)
	query  url.Values  // added to every request's query (apikey etc.)
	secret string      // scrubbed from any error text
}

func newAPI(name string, client *http.Client, secret string) *api {
	if client == nil {
		client = &http.Client{Timeout: 25 * time.Second}
	}
	return &api{name: name, client: client, header: http.Header{}, query: url.Values{}, secret: secret}
}

func bearer(name, key string, client *http.Client) *api {
	a := newAPI(name, client, key)
	a.header.Set("Authorization", "Bearer "+key)
	return a
}

// body kinds for request
type form url.Values
type multipartForm map[string]string
type jsonBody struct{ v any }

type response struct {
	status int
	header http.Header
	body   []byte
}

func (a *api) do(ctx context.Context, method, rawURL string, query url.Values, body any) (*response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%s: bad url", a.name)
	}
	q := u.Query()
	for k, v := range a.query {
		q[k] = v
	}
	for k, v := range query {
		q[k] = v
	}
	u.RawQuery = q.Encode()

	var rd io.Reader
	ctype := ""
	switch b := body.(type) {
	case nil:
	case form:
		rd = strings.NewReader(url.Values(b).Encode())
		ctype = "application/x-www-form-urlencoded"
	case multipartForm:
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for k, v := range b {
			_ = mw.WriteField(k, v)
		}
		_ = mw.Close()
		rd = &buf
		ctype = mw.FormDataContentType()
	case jsonBody:
		raw, err := json.Marshal(b.v)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(raw)
		ctype = "application/json"
	default:
		return nil, fmt.Errorf("%s: unsupported body", a.name)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", a.name, err)
	}
	for k, v := range a.header {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	res, err := a.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL, it may hold the key
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("%s did not answer in time", a.name)
		}
		return nil, fmt.Errorf("%s: %s", a.name, a.scrub(err.Error()))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("%s: reading reply: %s", a.name, a.scrub(err.Error()))
	}
	return &response{status: res.StatusCode, header: res.Header, body: raw}, nil
}

func (a *api) scrub(s string) string {
	if a.secret != "" {
		s = strings.ReplaceAll(s, a.secret, "***")
	}
	return s
}

// fail builds an operator-facing error from an upstream message.
func (a *api) fail(status int, msg string) error {
	msg = strings.TrimSpace(a.scrub(msg))
	switch {
	case msg != "" && status > 0:
		return fmt.Errorf("%s: %s (HTTP %d)", a.name, msg, status)
	case msg != "":
		return fmt.Errorf("%s: %s", a.name, msg)
	case status == 401 || status == 403:
		return fmt.Errorf("%s rejected the API key (HTTP %d)", a.name, status)
	case status == 429:
		return fmt.Errorf("%s is rate limiting requests, try again shortly", a.name)
	default:
		return fmt.Errorf("%s answered HTTP %d", a.name, status)
	}
}

// decode unmarshals JSON into v, with a readable error.
func (a *api) decode(r *response, v any) error {
	if len(bytes.TrimSpace(r.body)) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.body, v); err != nil {
		if r.status >= 400 {
			return a.fail(r.status, "")
		}
		return fmt.Errorf("%s sent a reply this plugin doesn't understand", a.name)
	}
	return nil
}

// flexString accepts a JSON string or number.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(strings.Trim(string(b), `"`))
	return nil
}

// flexInt accepts a JSON number, numeric string, bool or null.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	switch s {
	case "", "null", "false":
		*f = 0
		return nil
	case "true":
		*f = 1
		return nil
	}
	var n json.Number = json.Number(s)
	if i, err := n.Int64(); err == nil {
		*f = flexInt(i)
		return nil
	}
	if x, err := n.Float64(); err == nil {
		*f = flexInt(int64(x))
		return nil
	}
	*f = 0
	return nil
}

// flexFloat accepts a JSON number or numeric string.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	var n json.Number = json.Number(s)
	x, err := n.Float64()
	if err != nil {
		*f = 0
		return nil
	}
	*f = flexFloat(x)
	return nil
}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func unixTime(n int64) time.Time {
	if n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}

func clampPct(p float64) float64 {
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}
