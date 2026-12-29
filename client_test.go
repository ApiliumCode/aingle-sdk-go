package aingle_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	aingle "github.com/ApiliumCode/aingle-sdk-go"
)

func TestObjectFiltersAndAuth(t *testing.T) {
	filters := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" || r.URL.Path != "/api/v1/triples" || r.Method != "GET" {
			t.Error("unexpected request")
		}
		filters <- r.URL.Query().Get("object")
		w.Write([]byte(`{"triples":[],"total":0,"limit":100,"offset":0}`))
	}))
	defer server.Close()
	c := aingle.NewClient(aingle.WithBaseURL(server.URL), aingle.WithToken("test"))
	ctx := context.Background()
	for _, literal := range []string{"true", "42", "null", `{"node":"urn:x"}`, `"quoted"`, "á+ &\n"} {
		if _, err := c.ListTriples(ctx, aingle.ListTriplesOptions{Object: literal}); err != nil {
			t.Fatal(err)
		}
		var received string
		if err := json.Unmarshal([]byte(<-filters), &received); err != nil || received != literal {
			t.Errorf("literal changed: %q", literal)
		}
	}
	for _, value := range []any{false, 0, 1.25, "", aingle.NodeRef{Node: "urn:x"}} {
		if _, err := c.ListTriplesByObject(ctx, value, aingle.ListTriplesOptions{}); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(value)
		if got := <-filters; got != string(want) {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if _, err := c.ListTriplesByObject(ctx, nil, aingle.ListTriplesOptions{}); err == nil {
		t.Fatal("accepted nil")
	}
	if _, err := c.ListTriplesByObject(ctx, 0, aingle.ListTriplesOptions{Object: "x"}); err == nil {
		t.Fatal("ambiguous filter")
	}
}

func TestTypedErrorAndPattern(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query" {
			var pattern map[string]any
			if err := json.NewDecoder(r.Body).Decode(&pattern); err != nil {
				t.Error(err)
			}
			want := map[string]any{"subject": "urn:s", "predicate": "urn:p", "object": map[string]any{"node": "urn:o"}}
			if !reflect.DeepEqual(pattern, want) {
				t.Error("pattern did not round trip")
			}
			w.Write([]byte(`{"matches":[],"total":0}`))
			return
		}
		http.Error(w, `{"error":"missing"}`, 404)
	}))
	defer server.Close()
	c := aingle.NewClient(aingle.WithBaseURL(server.URL))
	ctx := context.Background()
	_, err := c.GetTriple(ctx, "unknown")
	var api *aingle.AIngleError
	if !errors.As(err, &api) || api.Status != 404 || api.Message != "missing" {
		t.Fatal(err)
	}
	for _, obj := range []any{aingle.NodeRef{Node: "<urn:o>"}, map[string]any{"node": "<urn:o>"}} {
		_, err = c.Query(ctx, aingle.QueryRequest{Subject: "<urn:s>", Predicate: "<urn:p>", Object: obj})
		if err != nil {
			t.Fatal(err)
		}
	}
}
