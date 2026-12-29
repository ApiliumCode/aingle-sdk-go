// Package connect signs and delivers version 1 producer events to a local
// AIngle Connect webhook. It does not open a Studio workspace or retain keys.
package connect

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zeebo/blake3"
)

const domain = "aingle-connect-v1\n"

var (
	// ErrEvent indicates a malformed event or invalid signing material.
	ErrEvent  = errors.New("connect: invalid event, key or signature")
	name      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,96}$`)
	iri       = regexp.MustCompile(`^(https?://|urn:)[^<>"{}|\\^\x00-\x20]+$`)
	timestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

// Event is an immutable signed message. Reuse it for retries, including
// after an ambiguous timeout. The zero value cannot be sent.
type Event struct {
	raw                        []byte
	signature, subject, digest string
}

// Bytes returns a copy of the exact signed JSON body, excluding the domain prefix.
func (e *Event) Bytes() []byte { return bytes.Clone(e.raw) }

// Signature returns the lowercase hexadecimal Ed25519 signature.
func (e *Event) Signature() string { return e.signature }

// Subject returns the stable event IRI.
func (e *Event) Subject() string { return e.subject }

// Digest returns the lowercase hexadecimal BLAKE3-256 hash of the JSON body.
func (e *Event) Digest() string { return e.digest }

// Sign validates and signs raw UTF-8 JSON with a caller-owned Ed25519 key.
// The signature covers "aingle-connect-v1\n" followed by raw, byte for byte.
func Sign(raw []byte, key ed25519.PrivateKey) (*Event, error) {
	if len(key) != ed25519.PrivateKeySize || !key.Equal(ed25519.NewKeyFromSeed(key.Seed())) {
		return nil, ErrEvent
	}
	e, err := parse(raw)
	if err != nil {
		return nil, err
	}
	e.signature = hex.EncodeToString(ed25519.Sign(key, append([]byte(domain), e.raw...)))
	return e, nil
}

// Verify restores a signed event from its original bytes and signature.
// Supply a public key independently pinned for the producer.
func Verify(raw []byte, signature string, public ed25519.PublicKey) (*Event, error) {
	if len(public) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize*2 || signature != strings.ToLower(signature) {
		return nil, ErrEvent
	}
	sig, err := hex.DecodeString(signature)
	if err != nil {
		return nil, ErrEvent
	}
	e, err := parse(raw)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(public, append([]byte(domain), e.raw...), sig) {
		return nil, ErrEvent
	}
	e.signature = signature
	return e, nil
}

func parse(raw []byte) (*Event, error) {
	if len(raw) > 16*1024 {
		return nil, ErrEvent
	}
	fields, ok := object(raw)
	if !ok {
		return nil, ErrEvent
	}
	for k, v := range fields {
		switch k {
		case "source", "id", "agent", "kind", "summary", "occurredAt", "supersedes":
			if _, ok := v.(string); !ok {
				return nil, ErrEvent
			}
		case "dependsOn":
		default:
			return nil, ErrEvent
		}
	}
	source, _ := fields["source"].(string)
	id, _ := fields["id"].(string)
	if !name.MatchString(source) || !name.MatchString(id) {
		return nil, ErrEvent
	}
	subject := "urn:aingle:event:v1:" + source + ":" + id
	summary, _ := fields["summary"].(string)
	at, _ := fields["occurredAt"].(string)
	if !validIRI(fields["agent"]) || strings.TrimSpace(summary) == "" || strings.ContainsRune(summary, 0) || utf8.RuneCountInString(summary) > 2048 {
		return nil, ErrEvent
	}
	if t, err := time.Parse(time.RFC3339Nano, at); err != nil || t.Year() == 0 || !timestamp.MatchString(at) {
		return nil, ErrEvent
	}
	target, present := fields["supersedes"]
	switch fields["kind"] {
	case "correction":
		if !validIRI(target) || target == subject {
			return nil, ErrEvent
		}
	case "memory", "decision", "action", "outcome", "fact":
		if present {
			return nil, ErrEvent
		}
	default:
		return nil, ErrEvent
	}
	if deps, present := fields["dependsOn"]; present {
		list, ok := deps.([]any)
		if !ok || len(list) > 32 {
			return nil, ErrEvent
		}
		seen := map[string]bool{subject: true}
		for _, v := range list {
			s, _ := v.(string)
			if !validIRI(s) || seen[s] {
				return nil, ErrEvent
			}
			seen[s] = true
		}
	}
	sum := blake3.Sum256(raw)
	return &Event{raw: bytes.Clone(raw), subject: subject, digest: hex.EncodeToString(sum[:])}, nil
}

func validIRI(v any) bool {
	s, ok := v.(string)
	return ok && utf8.RuneCountInString(s) <= 1024 && iri.MatchString(s)
}

// Both wire formats require unique, case-sensitive top-level keys.
// json.Unmarshal into a struct would silently accept duplicates and aliases.
func object(raw []byte) (map[string]any, bool) {
	if !json.Valid(raw) || !utf8.Valid(raw) || !pairedEscapes(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]any)
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, exists := fields[key]; exists {
			return nil, false
		}
		var value any
		if d.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	return fields, true
}

// encoding/json replaces unpaired UTF-16 surrogate escapes with U+FFFD.
// Reject those before decoding, as the Connect service does. Input is valid JSON.
func pairedEscapes(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' {
			continue
		}
		i++
		if b[i] != 'u' {
			continue
		}
		unit, _ := strconv.ParseUint(string(b[i+1:i+5]), 16, 16)
		i += 4
		if unit < 0xd800 || unit > 0xdfff {
			continue
		}
		if unit >= 0xdc00 || i+6 >= len(b) || b[i+1] != '\\' || b[i+2] != 'u' {
			return false
		}
		next, _ := strconv.ParseUint(string(b[i+3:i+7]), 16, 16)
		if next < 0xdc00 || next > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}
