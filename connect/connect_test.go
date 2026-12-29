package connect_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ApiliumCode/aingle-sdk-go/connect"
)

type vector struct{ Raw, PublicKey, Signature, Digest, Subject string }

func sample(t *testing.T) vector {
	t.Helper()
	var v vector
	b, err := os.ReadFile("testdata/connect-vector.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestProducerVector(t *testing.T) {
	v := sample(t)
	pub, err := hex.DecodeString(v.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(v.Raw)
	event, err := connect.Verify(raw, v.Signature, pub)
	if err != nil {
		t.Fatal(err)
	}
	if event.Subject() != v.Subject || event.Digest() != v.Digest || event.Signature() != v.Signature {
		t.Fatal("vector mismatch")
	}
	if _, err = connect.Verify(append(raw, ' '), v.Signature, pub); err == nil {
		t.Fatal("altered bytes accepted")
	}
	pub[0] ^= 1
	if _, err = connect.Verify(raw, v.Signature, pub); err == nil {
		t.Fatal("untrusted key accepted")
	}
}

func TestSignRejectsInvalidInput(t *testing.T) {
	v := sample(t)
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := connect.Sign([]byte(v.Raw), key[:32]); err == nil {
		t.Fatal("accepted short key")
	}
	for _, bad := range []string{
		"", v.Raw + "{}", strings.Repeat(" ", 16385), "{" + `"id":"wrong",` + v.Raw[1:],
		"{" + `"extra":null,` + v.Raw[1:], strings.Replace(v.Raw, "decision", "correction", 1),
		strings.Replace(v.Raw, "case-015", "bad/id", 1), strings.Replace(v.Raw, "2026-12-29", "2026-02-31", 1),
		strings.Replace(v.Raw, "urn:evidence:abc", v.Subject, 1), strings.Replace(v.Raw, "東京", `\ud800`, 1),
		strings.Replace(v.Raw, "urn:agent:lab", "", 1), strings.Replace(v.Raw, `"source"`, `"Source"`, 1),
	} {
		if _, err := connect.Sign([]byte(bad), key); err == nil {
			t.Error("accepted invalid event")
		}
	}
}

func TestSendExactBytesAndRetry(t *testing.T) {
	v := sample(t)
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	raw := []byte(v.Raw + "\n")
	expected := bytes.Clone(raw)
	event, err := connect.Sign(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = '!'
	event.Bytes()[0] = '?'
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sig, err := hex.DecodeString(r.Header.Get("X-AIngle-Signature"))
		if err != nil || !bytes.Equal(b, expected) || !ed25519.Verify(pub, append([]byte("aingle-connect-v1\n"), b...), sig) {
			t.Error("invalid delivery")
		}
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/events" || r.Header.Get("Content-Type") != "application/json" || r.ContentLength != int64(len(expected)) {
			t.Error("invalid request")
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(503)
			fmt.Fprint(w, `{"error":"unavailable"}`)
			return
		}
		if n == 2 {
			w.WriteHeader(201)
		}
		json.NewEncoder(w).Encode(connect.Receipt{Subject: v.Subject, Digest: event.Digest(), Action: strings.Repeat("a", 64), Duplicate: n > 2})
	}))
	defer server.Close()
	c, err := connect.NewClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var status *connect.HTTPError
	if _, err = c.Send(context.Background(), event); !errors.As(err, &status) || status.Status != 503 || status.Code != "unavailable" {
		t.Fatal(err)
	}
	for _, duplicate := range []bool{false, true} {
		receipt, err := c.Send(context.Background(), event)
		if err != nil || receipt.Duplicate != duplicate || receipt.Subject != v.Subject {
			t.Fatal("unexpected receipt", err)
		}
	}
	if calls.Load() != 3 {
		t.Error("unexpected retry")
	}
}

func TestLocalOnly(t *testing.T) {
	for _, base := range []string{"http://localhost:9000", "http://127.0.0.1:0", "http://user@127.0.0.1:9000", "https://127.0.0.1:9000", "http://127.0.0.1:123/path", "http://127.0.0.1:123?query", "http://127.0.0.1:123#frag", "http://127.0.0.1.example:123"} {
		if _, err := connect.NewClient(base); err == nil {
			t.Errorf("accepted %q", base)
		}
	}
	v := sample(t)
	pub, _ := hex.DecodeString(v.PublicKey)
	event, err := connect.Verify([]byte(v.Raw), v.Signature, pub)
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("redirect followed") }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer origin.Close()
	c, err := connect.NewClient(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(context.Background(), event); err == nil {
		t.Fatal("accepted redirect")
	}
}

func TestInvalidReceipts(t *testing.T) {
	v := sample(t)
	pub, _ := hex.DecodeString(v.PublicKey)
	event, err := connect.Verify([]byte(v.Raw), v.Signature, pub)
	if err != nil {
		t.Fatal(err)
	}
	action := strings.Repeat("a", 64)
	valid := fmt.Sprintf(`{"subject":%q,"digest":%q,"action":%q,"duplicate":false}`, v.Subject, v.Digest, action)
	for _, bad := range []string{
		valid + valid, valid + strings.Repeat(" ", 65536), `{"duplicate":true,` + valid[1:],
		strings.Replace(valid, v.Subject, "foreign", 1), strings.Replace(valid, v.Digest, action, 1),
		strings.Replace(valid, action, "short", 1), strings.Replace(valid, "false", "true", 1),
		strings.Replace(valid, "false", "null", 1), strings.Replace(valid, `,"duplicate":false`, "", 1),
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			fmt.Fprint(w, bad)
		}))
		c, err := connect.NewClient(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Send(context.Background(), event)
		server.Close()
		if !errors.Is(err, connect.ErrReceipt) {
			t.Error("invalid receipt accepted", err)
		}
	}
}
