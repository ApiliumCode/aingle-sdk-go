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

func TestSignedRelations(t *testing.T) {
	v := sample(t)
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	key := ed25519.NewKeyFromSeed(seed)
	link := `{"predicate":"urn:aingle:relation:v1:paidBy","object":"urn:aingle:entity:v1:lab:Account:` + strings.Repeat("a", 64) + `"}`
	body := func(links string) []byte {
		return []byte(v.Raw[:len(v.Raw)-1] + `,"relations":` + links + `}`)
	}
	one := "[" + link + "]"
	shared := strings.Replace(one, "entity:v1:lab", "shared:v1:"+strings.Repeat("b", 64), 1)
	signed, err := connect.Sign(body(shared), key)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Signature() != "d5ef0c44efa3f6aa9ef240f3374e46094eb97116855778d1a89cd61d005a48b1745b6f2c403cfa4325b8ce5aa0fd4d69ff8cb6f35fc4e5501bdc59c7e0b9ac0c" {
		t.Fatal("cross-language shared relationship vector mismatch")
	}
	if _, err := connect.Verify(body(shared), signed.Signature(), key.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	raw := body(one)
	event, err := connect.Sign(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	// Same UTF-8 bytes and test seed as the Python and JavaScript producers.
	if event.Signature() != "47692b0b6bfcd49f456af54be9b9567f44bb565522de4415ee6829a19da9e9b7e01ca1aa766caab2b7b4a75dd96408d10e438da979a456f9c22feba695afdb0d" || event.Subject() != v.Subject {
		t.Fatal("cross-language relationship vector mismatch")
	}
	if _, err := connect.Verify(raw, event.Signature(), key.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	var links []string
	for i := 0; i < 5; i++ {
		links = append(links, strings.Replace(link, "paidBy", fmt.Sprintf("paidBy%d", i), 1))
	}
	if _, err := connect.Sign(body("["+strings.Join(links[:4], ",")+"]"), key); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"null", "[]", "{}", "[null]", "[1]", `[{"predicate":"x"}]`,
		"[" + strings.Join(links, ",") + "]",
		"[" + link + "," + strings.Replace(link, "Account", "Customer", 1) + "]",
		strings.Replace(one, `"predicate":`, `"predicate":"x","predicate":`, 1),
		strings.Replace(one, `"object":`, `"\u006fbject":"x","object":`, 1),
		strings.Replace(one, `"object":`, `"field":"private","object":`, 1),
		strings.Replace(one, "lab:Account", "other:Account", 1),
		strings.Replace(one, "Account", "_x", 1),
		strings.Replace(one, "paidBy", strings.Repeat("x", 49), 1),
		strings.Replace(one, "paidBy", "0x", 1),
		strings.Replace(one, "relation", "decision", 1),
		strings.Replace(one, "aaaa", "aaaA", 1),
		strings.Replace(one, "aaaa", "aaa", 1),
		strings.Replace(shared, "bb", "b", 1),
		strings.Replace(shared, "bb", "Bb", 1),
		strings.Replace(shared, "Account", "_Account", 1),
		strings.Replace(shared, "aaaa", "aaaA", 1),
		strings.Replace(shared, "shared", "entity", 1),
		strings.Replace(shared, "shared:v1", "shared:v2", 1),
	} {
		if _, err := connect.Sign(body(bad), key); !errors.Is(err, connect.ErrEvent) {
			t.Errorf("accepted invalid relations %s", bad)
		}
	}
}
