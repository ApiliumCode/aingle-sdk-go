# AIngle SDK for Go

Go SDK for [AIngle](https://apilium.com), the verifiable memory cortex for AI agents.

AIngle Cortex gives an agent durable memory and a semantic graph over plain HTTP.
You can remember facts, recall them by text or tags, run vector similarity search,
and store subject-predicate-object triples that you can query by pattern.
The REST client uses the Go standard library. The optional `connect` package
uses BLAKE3 to check delivery receipts from a local AIngle Connect webhook.

## Installation

This checkout contains **0.15.0-dev** for Go 1.21 or newer. To try it from
another Go module, replace the module path with the absolute path to this
checkout, import the packages you use and run the following commands.

```bash
go mod edit -replace=github.com/ApiliumCode/aingle-sdk-go=/path/to/aingle-sdk-go
go mod tidy
go build ./...
```

For a published revision use `go get github.com/ApiliumCode/aingle-sdk-go@latest`.
The development API may be newer than that revision.

## Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"

	aingle "github.com/ApiliumCode/aingle-sdk-go"
)

func main() {
	// Defaults to http://127.0.0.1:19090. Add options as needed.
	client := aingle.NewClient()

	ctx := context.Background()

	// Remember a fact.
	remembered, err := client.Remember(ctx, aingle.RememberRequest{
		EntryType:  "note",
		Data:       map[string]any{"text": "The launch is on Friday."},
		Tags:       []string{"launch", "schedule"},
		Importance: 0.8,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("remembered %s\n", remembered.ID)

	// Recall it by text.
	results, err := client.Recall(ctx, aingle.RecallRequest{
		Text: "when is the launch",
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range results {
		fmt.Printf("[%.2f] %s: %v\n", r.Relevance, r.EntryType, r.Data)
	}
}
```

## Configuration

`NewClient` takes functional options. All are optional.

```go
client := aingle.NewClient(
	aingle.WithBaseURL("http://127.0.0.1:19090"),
	aingle.WithToken("my-namespace-token"),
	aingle.WithTimeout(15*time.Second),
)
```

## Triples and the semantic graph

A triple is a subject, a predicate, and an object. The object is an untagged
value: a string, number, boolean, or an IRI node reference. Use `NodeRef` to
build a node reference, which serializes to `{"node": "..."}`.

```go
// Object as a string literal.
_, err := client.CreateTriple(ctx, "alice", "knows", "bob")

// Object as a node reference (IRI).
_, err = client.CreateTriple(ctx, "alice", "homepage",
	aingle.NodeRef{Node: "http://example.org/alice"})

// Query by pattern. Leave a field empty to treat it as a wildcard.
res, err := client.Query(ctx, aingle.QueryRequest{Subject: "alice"})
for _, t := range res.Matches {
	fmt.Printf("%s %s %v\n", t.Subject, t.Predicate, t.Object)
}
```

On output, a triple's `Object` decodes into `interface{}`. A node reference
decodes into a `map[string]any` with a `node` key.

Use Cortex 0.15 or newer for exact list filters. Older servers can ignore the
object filter. The examples below distinguish text, numbers and nodes.

```go
opts := aingle.ListTriplesOptions{Subject: "urn:alice"}
// A string in Object always selects literal text, even when it looks like JSON.
text, err := client.ListTriples(ctx, aingle.ListTriplesOptions{Object: "42"})
number, err := client.ListTriplesByObject(ctx, 42, opts)
node, err := client.ListTriplesByObject(ctx, aingle.NodeRef{Node: "urn:bob"}, opts)
```

An empty `ListTriplesOptions.Object` leaves the filter unset. Pass `""` to
`ListTriplesByObject` to match an empty literal. Subject, predicate and node
filters accept the angle-bracketed names returned by Cortex.

## Send a signed event to Connect

Enable the local Connect webhook in an editable Studio 0.15 project. Pin the
producer's Ed25519 public key under its source name in the operator's
`sources` map. Use the 32-byte public key encoded as lowercase hex. The
producer keeps the private key. The Studio service has its own linked identity.

An event is a UTF-8 JSON object of at most 16 KiB. For example,

```json
{"source":"lab","id":"d1","kind":"decision","agent":"urn:agent:lab","occurredAt":"2026-12-29T10:00:00Z","summary":"Review approved","dependsOn":["urn:evidence:abc"]}
```

Keep personal data and secrets out of the signed body. Studio retains the
exact bytes in the graph history. Use a new ID and a `supersedes` IRI for a
`correction`. Other supported kinds are `memory`, `decision`, `action`, `outcome`
and `fact`. Each source and ID must match `[A-Za-z0-9._-]{1,96}`. Use at most
32 distinct evidence IRIs in the optional `dependsOn` array.

Optionally include one to four signed links in `relations`. Each object has
exactly two fields. Use a distinct `predicate` for each link. A local
`object` must match the event source, as in this example for `lab`.

```json
[{"predicate":"urn:aingle:relation:v1:paidBy","object":"urn:aingle:entity:v1:lab:Account:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]
```

The role and entity type must match `[A-Za-z][A-Za-z0-9_]{0,47}`. Supply an
opaque 64-character lowercase hexadecimal identifier. The SDK signs the
provided value verbatim. Keep raw business identifiers outside the event.

A Studio observer with an approved cross-source mapping can also emit
`urn:aingle:shared:v1:<scope>:<Entity>:<digest>`. The scope and digest each
contain 64 lowercase hexadecimal characters. The SDK checks the format and
signs the link as supplied. Studio controls approval. Keep the correlation
secret out of the event.

```go
package producer

import (
    "context"
    "crypto/ed25519"

    "github.com/ApiliumCode/aingle-sdk-go/connect"
)

func deliver(ctx context.Context, raw []byte, key ed25519.PrivateKey) (*connect.Receipt, error) {
    client, err := connect.NewClient("http://127.0.0.1:48189")
    if err != nil {
        return nil, err
    }
    event, err := connect.Sign(raw, key)
    if err != nil {
        return nil, err
    }
    return client.Send(ctx, event)
}
```

The client sends one POST to `/v1/events`, with no proxy, redirects or
automatic retries. It signs `aingle-connect-v1\n` followed by the unmodified
body. If a timeout leaves delivery uncertain, retry `client.Send(ctx, event)`
with a fresh context and the same event. After a restart, restore the event
with `connect.Verify(raw, signature, pinnedPublicKey)`. You can obtain the
original body and lowercase hex signature from `event.Bytes()` and
`event.Signature()`. Protect those values as you would the original data.

The client checks the subject, BLAKE3-256 body digest, action hash format and
duplicate flag against the HTTP response. A first delivery returns 201 and a
replay returns 200 with `Duplicate` set. A 409 `collision` indicates a reused
ID with different content. Inspect `*connect.HTTPError` for service errors and
`connect.ErrReceipt` for inconsistent successful responses. A delivery receipt
alone does not verify the Studio action signature or its inclusion in history.

## Read a historical revision

The `history` package uses Studio's opt-in read-only History v1 service.
Obtain a reader grant from the project operator and keep it outside source
control. Its `endpoint`, `signer`, `keyId` and `secret` fields are the four
arguments to `history.NewClient`. The endpoint must be a literal origin such
as `http://127.0.0.1:48190`, without a trailing slash. Check the project
signer through an independent trusted channel before using a new grant.

```go
package reader

import (
    "context"

    "github.com/ApiliumCode/aingle-sdk-go/history"
)

func inspect(ctx context.Context, endpoint, signer, keyID, secret, evidence, target string) (*history.Impact, error) {
    client, err := history.NewClient(endpoint, signer, keyID, secret)
    if err != nil {
        return nil, err
    }
    head, err := client.Head(ctx)
    if err != nil {
        return nil, err
    }
    return client.Impact(ctx, evidence, history.Options{
        Base: head.Base, Target: target, Limit: 32, Depth: 4,
    })
}
```

`Base` pins the current head. `Target` selects the revision to inspect. Set
both to `head.Base` for the latest view. A 409 can indicate a concurrent
change. Read the head again before deciding whether to repeat the query.
Use `client.Memory(ctx, agentIRI, history.Options{Base: head.Base, Target: target})`
for agent or event records. Limit defaults to 32 and accepts 1–128. Depth is
for impact only, defaults to 4 and accepts 1–8.

Check `Missing` and `Truncated` before drawing conclusions. A decision's
`Path` is an ordered list of IDs from `Rows`. Each edge points back to its
predecessor through `dependsOn`. The client checks the path, revision, project,
subject and bounds. It verifies the response HMAC against a fresh authenticated
request before parsing the JSON. This authenticates the local service. The
optional `VerifiedProducer` field reports Studio's check of a producer signature.
Raw events and producer proofs are outside this projection.

Handle `*history.HTTPError` by status. A revoked reader can receive 401, a
missing scope 403 and a busy service 429. Errors omit remote response bodies.
The client uses no cookies, proxies or redirects. Requests are capped at 8 KiB,
responses at 4 MiB and each call at 30 seconds or the shorter context deadline.

## Error handling

Non-2xx responses return a typed `*AIngleError` carrying the HTTP status and a
message.

```go
_, err := client.GetTriple(ctx, "missing-id")
var apiErr *aingle.AIngleError
if errors.As(err, &apiErr) {
	fmt.Printf("status %d: %s\n", apiErr.Status, apiErr.Message)
}
```

## API reference

| Method | Description |
|--------|-------------|
| `Health(ctx)` | Server health and subsystem status |
| `Stats(ctx)` | Graph and server statistics |
| `Remember(ctx, req)` | Store a memory entry, returns its id |
| `Recall(ctx, req)` | Retrieve memories by text, tags, or type |
| `Search(ctx, req)` | Vector search over long-term memory. Newly remembered entries can remain in short-term memory. |
| `MemoryStats(ctx)` | Short and long term memory statistics |
| `Forget(ctx, id)` | Delete a memory entry |
| `CreateTriple(ctx, subject, predicate, object)` | Insert a triple |
| `CreateTriples(ctx, triples)` | Insert an atomic batch of `CreateTripleRequest` values |
| `ListTriples(ctx, opts)` | List triples with optional filters |
| `ListTriplesByObject(ctx, object, opts)` | List by typed object and optional name and page filters |
| `GetTriple(ctx, id)` | Fetch a triple by id |
| `DeleteTriple(ctx, id)` | Delete a triple by id |
| `Query(ctx, req)` | Match triples against a pattern |
| `Subjects(ctx, opts)` | List distinct subjects |
| `Predicates(ctx, opts)` | List distinct predicates |

## Verification

```bash
go test ./...
go vet ./...
AINGLE_CORTEX_BIN=/path/to/aingle-cortex go test -count=1 -run TestCortex -v .
```

The integration test starts a temporary in-memory Cortex node on loopback.
The Connect tests run with local test servers and a shared public signature
vector in `connect/testdata/connect-vector.json`.

## License

Apache-2.0, see [LICENSE](LICENSE).

## Links

- [AIngle Core](https://github.com/ApiliumCode/aingle)
- [Documentation](https://docs.apilium.com)
