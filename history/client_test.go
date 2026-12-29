package history_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ApiliumCode/aingle-sdk-go/history"
)

var (
	signer = strings.Repeat("a", 64)
	secret = strings.Repeat("b", 64)
	base   = strings.Repeat("c", 64)
	target = strings.Repeat("d", 64)
	edge   = strings.Repeat("e", 64)
	opts   = history.Options{Base: base, Target: target}
)

const root = "urn:root"
const child = "urn:aingle:event:v1:lab:x"

func mac(text string) string {
	key, _ := hex.DecodeString(secret)
	h := hmac.New(sha256.New, key)
	io.WriteString(h, text)
	return hex.EncodeToString(h.Sum(nil))
}

func client(t *testing.T, handler http.HandlerFunc) *history.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := history.NewClient(srv.URL, signer, "reader", secret)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reply(w http.ResponseWriter, r *http.Request, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AIngle-Mac", mac("aingle-history-response-v1\n"+r.Header.Get("X-AIngle-Mac")+"\n"+body))
	io.WriteString(w, body)
}

func projection(t *testing.T, impact bool) string {
	t.Helper()
	p := history.Projection{Native: true, Signer: signer, Subject: root, Base: base, Target: target, Missing: []string{},
		Rows: []history.Row{{Subject: child, Predicate: "urn:aingle:decision:v1:dependsOn", Object: map[string]any{"node": root},
			ID: edge, Origin: target, Actor: &history.Actor{Account: "studio", Key: base}, Depth: 1, VerifiedProducer: "lab"}}}
	record := history.Record{Subject: child, Kind: "decision", Depth: 1}
	var payload any
	if impact {
		payload = history.Impact{Projection: p, Decisions: []history.Decision{{Record: record, Path: []string{edge}}}}
	} else {
		p.Rows[0].Predicate = "urn:aingle:decision:v1:agent"
		payload = history.Memory{Projection: p, Records: []history.Record{record}}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBoundReads(t *testing.T) {
	ctx := context.Background()
	var nonces sync.Map
	memory, impact := projection(t, false), projection(t, true)
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		h := r.Header
		b, _ := io.ReadAll(r.Body)
		nonce := h.Get("X-AIngle-Nonce")
		stamp := h.Get("X-AIngle-Time")
		if _, seen := nonces.LoadOrStore(nonce, true); seen || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(nonce) || len(stamp) != 10 {
			t.Error("bad nonce or timestamp")
		}
		prefix := strings.Join([]string{"aingle-history-request-v1", signer, "reader", stamp, nonce, r.URL.Path, ""}, "\n")
		if r.Method != "POST" || h.Get("Content-Type") != "application/json" || h.Get("X-AIngle-Key") != "reader" || h.Get("X-AIngle-Mac") != mac(prefix+string(b)) {
			t.Error("invalid request authentication")
		}
		if h.Get("Cookie") != "" || strings.Contains(fmt.Sprint(h)+string(b), secret) {
			t.Error("credentials leaked")
		}
		w.Header().Set("Set-Cookie", "untrusted=true; Path=/")
		switch r.URL.Path {
		case "/v1/history/head":
			if string(b) != "{}" {
				t.Error("unexpected head body")
			}
			reply(w, r, fmt.Sprintf(`{"base":%q,"signer":%q}`, base, signer))
		case "/v1/history/memory", "/v1/history/impact":
			var q map[string]any
			if json.Unmarshal(b, &q) != nil || q["subject"] != root || q["base"] != base || q["target"] != target || len(q) != 3 {
				t.Error("wrong query")
			}
			if r.URL.Path == "/v1/history/memory" {
				reply(w, r, memory)
			} else {
				reply(w, r, impact)
			}
		default:
			t.Error("wrong path")
		}
	})
	if strings.Contains(fmt.Sprintf("%+v %#v", c, c), secret) {
		t.Fatal("unredacted grant")
	}
	head, err := c.Head(ctx)
	if err != nil || head.Base != base {
		t.Fatal("head", err)
	}
	m, err := c.Memory(ctx, root, opts)
	if err != nil || m.Records[0].Subject != child || m.Rows[0].VerifiedProducer != "lab" {
		t.Fatal("memory", err)
	}
	i, err := c.Impact(ctx, root, opts)
	if err != nil || i.Decisions[0].Path[0] != edge || i.Rows[0].Node() != root {
		t.Fatal("impact", err)
	}
}

func TestRejectsInvalidClientAndOptions(t *testing.T) {
	for _, origin := range []string{"http://127.0.0.1:0", "http://127.0.0.1:65536", "http://localhost:9000", "http://127.0.0.1:9000/", "http://x@127.0.0.1:9000", "http://127.0.0.1:9000?q=x"} {
		if _, err := history.NewClient(origin, signer, "reader", secret); !errors.Is(err, history.ErrRequest) {
			t.Error(origin)
		}
	}
	c := client(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid input reached service") })
	for _, invalid := range []history.Options{{Base: "bad", Target: target}, {Base: base, Target: target, Depth: 9}, {Base: base, Target: target, Limit: 129}, {Base: base, Target: target, Limit: -1}} {
		if _, err := c.Impact(context.Background(), root, invalid); !errors.Is(err, history.ErrRequest) {
			t.Fatal(err)
		}
	}
	if _, err := c.Memory(context.Background(), "urn:bad iri", opts); !errors.Is(err, history.ErrRequest) {
		t.Fatal(err)
	}
	if _, err := c.Memory(context.Background(), root, history.Options{Base: base, Target: target, Depth: 1}); !errors.Is(err, history.ErrRequest) {
		t.Fatal(err)
	}
}

func TestRejectsMismatchedProjections(t *testing.T) {
	good := projection(t, true)
	for _, mutate := range []func(string) string{
		func(s string) string { return strings.Replace(s, signer, base, 1) },
		func(s string) string { return strings.Replace(s, target, base, 1) },
		func(s string) string { return strings.Replace(s, root, "urn:foreign", 1) },
		func(s string) string { return strings.Replace(s, `"node":"urn:root"`, `"node":"urn:other"`, 1) },
		func(s string) string { return strings.Replace(s, "dependsOn", "agent", 1) },
		func(s string) string { return strings.Replace(s, edge, base, 1) },
		func(s string) string { return strings.Replace(s, `"depth":1`, `"depth":2`, 1) },
		func(s string) string { return strings.Replace(s, `"actor":`, `"source":null,"actor":`, 1) },
		func(s string) string { return strings.Replace(s, `"native":true`, `"native":false,"native":true`, 1) },
		func(s string) string { return strings.Replace(s, `"native":true`, `"Native":true`, 1) },
		func(s string) string { return strings.Replace(s, `"missing":[]`, `"missing":null`, 1) },
		func(s string) string { return s + "{}" },
	} {
		bad := mutate(good)
		c := client(t, func(w http.ResponseWriter, r *http.Request) { reply(w, r, bad) })
		if _, err := c.Impact(context.Background(), root, opts); !errors.Is(err, history.ErrResponse) {
			t.Fatal("invalid projection accepted", err)
		}
	}
}

func TestAuthenticationAndLimits(t *testing.T) {
	good := fmt.Sprintf(`{"signer":%q,"base":%q}`, signer, base)
	for _, mode := range []string{"missing", "replay", "tampered", "double", "oversized"} {
		mode := mode
		c := client(t, func(w http.ResponseWriter, r *http.Request) {
			tag := mac("aingle-history-response-v1\n" + r.Header.Get("X-AIngle-Mac") + "\n" + good)
			w.Header().Set("Content-Type", "application/json")
			body := good
			switch mode {
			case "missing":
				tag = ""
			case "replay":
				tag = mac("aingle-history-response-v1\n" + base + "\n" + good)
			case "tampered":
				body += " "
			case "double":
				w.Header().Add("X-AIngle-Mac", tag)
			case "oversized":
				body += strings.Repeat(" ", 4<<20)
			}
			w.Header().Add("X-AIngle-Mac", tag)
			io.WriteString(w, body)
		})
		if _, err := c.Head(context.Background()); !errors.Is(err, history.ErrResponse) {
			t.Fatal(mode, err)
		}
	}
}

func TestUntrustedStatus(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed redirect") }))
	defer destination.Close()
	for _, status := range []int{307, 401, 403, 409, 429} {
		status := status
		c := client(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", destination.URL)
			http.Error(w, "private error", status)
		})
		_, err := c.Head(context.Background())
		var e *history.HTTPError
		if !errors.As(err, &e) || e.Status != status || strings.Contains(err.Error(), "private") {
			t.Fatal("incorrect status handling", err)
		}
	}
}
