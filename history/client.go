// Package history reads historical memory and decision impact from a local
// Studio history service. The MAC authenticates the service response, not an
// independent signature by the event producer.
package history

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const (
	maxRequest  = 8 << 10
	maxResponse = 4 << 20
)

var (
	// ErrRequest indicates invalid credentials, an invalid origin or query options.
	ErrRequest = errors.New("history: invalid local origin, credentials or request")
	// ErrTransport signals a connection or response read failure.
	ErrTransport = errors.New("history: local transport failed")
	// ErrResponse indicates a missing MAC, invalid response or mismatched query.
	ErrResponse   = errors.New("history: unauthenticated or inconsistent response")
	originPattern = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{0,4})$`)
	hashPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	aliasPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// HTTPError contains only the status. Error bodies are never trusted.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("history: HTTP %d", e.Status) }

// Client is a read-only client for one project and one reader grant.
type Client struct {
	origin, signer, keyID string
	secret                []byte
	transport             *http.Transport
}

func (c Client) String() string   { return "history.Client{redacted}" }
func (c Client) GoString() string { return c.String() }

// NewClient expects the origin, project signing key, reader alias and secret
// from a trusted reader grant. The signer and secret are 64 lowercase hex digits.
func NewClient(origin, signer, keyID, secret string) (*Client, error) {
	m := originPattern.FindStringSubmatch(origin)
	if m == nil || !hashPattern.MatchString(signer) || !aliasPattern.MatchString(keyID) || !hashPattern.MatchString(secret) {
		return nil, ErrRequest
	}
	if port, _ := strconv.Atoi(m[1]); port > 65535 {
		return nil, ErrRequest
	}
	key, _ := hex.DecodeString(secret)
	return &Client{origin: origin, signer: signer, keyID: keyID, secret: key,
		transport: &http.Transport{DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192},
	}, nil
}

func (c *Client) mac(prefix string, body []byte) string {
	tag := hmac.New(sha256.New, c.secret)
	io.WriteString(tag, prefix)
	tag.Write(body)
	return hex.EncodeToString(tag.Sum(nil))
}

func (c *Client) request(ctx context.Context, op string, payload, result any) error {
	body, err := json.Marshal(payload)
	if c == nil || c.transport == nil || ctx == nil || err != nil || len(body) > maxRequest {
		return ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	path := "/v1/history/" + op
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return ErrRequest
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	nonce := hex.EncodeToString(random[:])
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	tag := c.mac("aingle-history-request-v1\n"+c.signer+"\n"+c.keyID+"\n"+stamp+"\n"+nonce+"\n"+path+"\n", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AIngle-Key", c.keyID)
	req.Header.Set("X-AIngle-Time", stamp)
	req.Header.Set("X-AIngle-Nonce", nonce)
	req.Header.Set("X-AIngle-Mac", tag)
	// RoundTrip never follows redirects, parses a Location or stores cookies.
	res, err := c.transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrTransport
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return &HTTPError{Status: res.StatusCode}
	}
	tags := res.Header.Values("X-AIngle-Mac")
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(res.Header.Values("Content-Type")) != 1 {
		return ErrResponse
	}
	if len(tags) != 1 || !hashPattern.MatchString(tags[0]) || res.ContentLength > maxResponse {
		return ErrResponse
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrTransport
	}
	if len(data) > maxResponse {
		return ErrResponse
	}
	want := c.mac("aingle-history-response-v1\n"+tag+"\n", data)
	if !hmac.Equal([]byte(want), []byte(tags[0])) {
		return ErrResponse
	}
	if !validWire(data, op) || json.Unmarshal(data, result) != nil {
		return ErrResponse
	}
	return nil
}

// Head identifies the verified tip and project signer.
type Head struct {
	Base   string `json:"base"`
	Signer string `json:"signer"`
}

// Head returns the current revision, bound to the pinned signer.
func (c *Client) Head(ctx context.Context) (*Head, error) {
	var h Head
	if err := c.request(ctx, "head", struct{}{}, &h); err != nil {
		return nil, err
	}
	if h.Signer != c.signer || !hashPattern.MatchString(h.Base) {
		return nil, ErrResponse
	}
	return &h, nil
}

// Options binds a query to the current Base and the historical Target.
// Zero selects the default Limit (32) and Impact depth (4).
type Options struct {
	Base   string `json:"base"`
	Target string `json:"target"`
	Limit  int    `json:"limit,omitempty"`
	Depth  int    `json:"depth,omitempty"`
}

type query struct {
	Options
	Subject string `json:"subject"`
}

func (c *Client) read(ctx context.Context, op, subject string, opts Options, result any) error {
	if !validIRI(subject) || !hashPattern.MatchString(opts.Base) || !hashPattern.MatchString(opts.Target) || opts.Limit < 0 || opts.Limit > 128 || opts.Depth < 0 || opts.Depth > 8 || op == "memory" && opts.Depth != 0 {
		return ErrRequest
	}
	return c.request(ctx, op, query{opts, subject}, result)
}

// Memory returns the records projected for an agent or event at Target.
func (c *Client) Memory(ctx context.Context, subject string, opts Options) (*Memory, error) {
	var result Memory
	if err := c.read(ctx, "memory", subject, opts, &result); err != nil {
		return nil, err
	}
	if !result.valid(c.signer, subject, opts) {
		return nil, ErrResponse
	}
	return &result, nil
}

// Impact follows evidence from a root subject to decisions, actions and outcomes.
func (c *Client) Impact(ctx context.Context, subject string, opts Options) (*Impact, error) {
	var result Impact
	if err := c.read(ctx, "impact", subject, opts, &result); err != nil {
		return nil, err
	}
	if !result.valid(c.signer, subject, opts) {
		return nil, ErrResponse
	}
	return &result, nil
}
