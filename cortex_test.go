package aingle_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	aingle "github.com/ApiliumCode/aingle-sdk-go"
)

// Never use a running node or a developer's default data directory.
func TestCortex(t *testing.T) {
	binary := os.Getenv("AINGLE_CORTEX_BIN")
	if binary == "" {
		t.Skip("set AINGLE_CORTEX_BIN to an AIngle Cortex 0.15 binary")
	}
	exe, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	ln.Close()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--memory", "--host", "127.0.0.1", "--port", port)
	cmd.Dir = t.TempDir()
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "AINGLE_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	c := aingle.NewClient(aingle.WithBaseURL("http://" + addr))
	for {
		if h, err := c.Health(ctx); err == nil && h.Status == "healthy" {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("Cortex did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	stats, err := c.Stats(ctx)
	if err != nil || stats.Graph.TripleCount != 0 {
		t.Fatal("expected a disposable empty graph", err)
	}
	t.Log("Cortex", stats.Server.Version)
	m, err := c.Remember(ctx, aingle.RememberRequest{EntryType: "note", Data: "go-sdk", Tags: []string{"test"}, Importance: 0.8, Embedding: []float64{1, 0, 0}})
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.Recall(ctx, aingle.RecallRequest{Tags: []string{"test"}})
	if err != nil || len(found) != 1 || found[0].ID != m.ID {
		t.Fatal("recall", err)
	}
	if _, err = c.Search(ctx, aingle.VectorSearchRequest{Embedding: []float64{1, 0, 0}, K: 1}); err != nil {
		t.Fatal(err)
	}
	if ms, err := c.MemoryStats(ctx); err != nil || ms.STMCount != 1 {
		t.Fatal("memory stats", err)
	}
	if err = c.Forget(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	first, err := c.CreateTriple(ctx, "urn:demo:1", "urn:pred", aingle.NodeRef{Node: "urn:demo:2"})
	if err != nil {
		t.Fatal(err)
	}
	triple, err := c.GetTriple(ctx, first.ID)
	if err != nil || triple.ID != first.ID {
		t.Fatal("read triple", err)
	}
	batch, err := c.CreateTriples(ctx, []aingle.CreateTripleRequest{
		{Subject: "urn:s", Predicate: "urn:p", Object: "42"},
		{Subject: "urn:s", Predicate: "urn:p", Object: 42},
		{Subject: "urn:s", Predicate: "urn:p", Object: `{"node":"urn:demo:2"}`},
		{Subject: "urn:s", Predicate: "urn:p", Object: "alpha"},
		{Subject: "urn:s", Predicate: "urn:p", Object: "beta"},
	})
	if err != nil || batch.Total != 5 || len(batch.Inserted) != 5 {
		t.Fatal("batch", err)
	}
	for _, s := range []string{"42", `{"node":"urn:demo:2"}`, "alpha"} {
		r, err := c.ListTriples(ctx, aingle.ListTriplesOptions{Object: s})
		if err != nil || r.Total != 1 || r.Triples[0].Object != s {
			t.Fatal("literal filter", s, err)
		}
	}
	one, err := c.ListTriplesByObject(ctx, 42, aingle.ListTriplesOptions{})
	if err != nil || one.Total != 1 || one.Triples[0].Object != float64(42) {
		t.Fatal("numeric filter", err)
	}
	nodes, err := c.ListTriplesByObject(ctx, aingle.NodeRef{Node: "urn:demo:2"}, aingle.ListTriplesOptions{Subject: triple.Subject, Predicate: triple.Predicate})
	if err != nil || nodes.Total != 1 || nodes.Triples[0].ID != first.ID {
		t.Fatal("node filter", err)
	}
	reused, err := c.ListTriplesByObject(ctx, triple.Object, aingle.ListTriplesOptions{})
	if err != nil || reused.Total != 1 || reused.Triples[0].ID != first.ID {
		t.Fatal("returned node filter", err)
	}
	query, err := c.Query(ctx, aingle.QueryRequest{Subject: triple.Subject, Predicate: triple.Predicate, Object: triple.Object})
	if err != nil || query.Total != 1 {
		t.Fatal("round-trip query", err)
	}
	subjects, err := c.Subjects(ctx, aingle.SubjectsOptions{Predicate: triple.Predicate})
	if err != nil || subjects.Total != 1 {
		t.Fatal("subjects", err)
	}
	predicates, err := c.Predicates(ctx, aingle.PredicatesOptions{Subject: triple.Subject})
	if err != nil || predicates.Total != 1 {
		t.Fatal("predicates", err)
	}
	if err = c.DeleteTriple(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
}
