package connect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrReceipt means a successful HTTP response did not confirm the event.
	ErrReceipt  = errors.New("connect: invalid receipt")
	errEndpoint = errors.New("connect: expected http://127.0.0.1:PORT")
	endpoint    = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{0,4})/?$`)
	hash        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Client sends events to one local Connect origin. It has no REST credentials.
type Client struct {
	url  string
	http *http.Client
}

// NewClient accepts a literal http://127.0.0.1:PORT origin. It bypasses proxies,
// refuses redirects and sets a 30-second timeout. Use a context for shorter deadlines.
func NewClient(origin string) (*Client, error) {
	m := endpoint.FindStringSubmatch(origin)
	if m == nil {
		return nil, errEndpoint
	}
	if port, _ := strconv.Atoi(m[1]); port > 65535 {
		return nil, errEndpoint
	}
	return &Client{
		url: strings.TrimSuffix(origin, "/") + "/v1/events",
		http: &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{DisableCompression: true, DisableKeepAlives: true, MaxResponseHeaderBytes: 8192},
		},
	}, nil
}

// Receipt identifies the confirmed Studio action. The service reports the
// action hash. Authenticating the action itself requires a separate DAG check.
type Receipt struct {
	Subject   string `json:"subject"`
	Digest    string `json:"digest"`
	Action    string `json:"action"`
	Duplicate bool   `json:"duplicate"`
}

// HTTPError contains only a status and a recognized Connect error code.
type HTTPError struct {
	Status int
	Code   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("connect: HTTP %d (%s)", e.Status, e.Code) }

// Send attempts one delivery. It checks the subject and BLAKE3 digest against
// the signed bytes, and the duplicate flag against the HTTP status.
func (c *Client) Send(ctx context.Context, event *Event) (*Receipt, error) {
	if c == nil || c.http == nil {
		return nil, errEndpoint
	}
	if event == nil || len(event.raw) == 0 {
		return nil, ErrEvent
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(event.raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AIngle-Signature", event.signature)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	const maxReceipt = 4096
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReceipt+1))
	if err != nil {
		return nil, err
	}
	fields, ok := object(data)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code, _ := fields["error"].(string)
		switch code {
		case "unauthorized", "invalid", "size", "collision", "conflict", "identityDenied", "witnessConflict", "partial", "unavailable", "integrity", "format", "length", "route", "request":
		default:
			code = "unexpected"
		}
		return nil, &HTTPError{Status: resp.StatusCode, Code: code}
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, ErrReceipt
	}
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" || len(data) > maxReceipt || !ok || len(fields) != 4 {
		return nil, ErrReceipt
	}
	action, _ := fields["action"].(string)
	duplicate, ok := fields["duplicate"].(bool)
	if !ok || duplicate != (resp.StatusCode == http.StatusOK) || !hash.MatchString(action) || fields["subject"] != event.subject || fields["digest"] != event.digest {
		return nil, ErrReceipt
	}
	return &Receipt{Subject: event.subject, Digest: event.digest, Action: action, Duplicate: duplicate}, nil
}
