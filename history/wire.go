package history

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/ApiliumCode/aingle-sdk-go/internal/wire"
)

// encoding/json accepts case-insensitive field names, duplicates and nulls
// for required values. Check the exact projection before decoding into Go types.
var fields = map[string][]string{
	"head":     {"signer", "base"},
	"memory":   {"native", "signer", "base", "target", "subject", "rows", "missing", "truncated", "records"},
	"impact":   {"native", "signer", "base", "target", "subject", "rows", "missing", "truncated", "decisions"},
	"row":      {"subject", "predicate", "object", "id", "origin", "actor", "depth"},
	"actor":    {"account", "key"},
	"object":   {"node"},
	"record":   {"subject", "kind", "depth"},
	"decision": {"subject", "kind", "depth", "path"},
}

var bounds = map[string]int{"rows": 1024, "records": 128, "decisions": 128, "missing": 129, "path": 8}

func validWire(data []byte, op string) bool {
	if !wire.ValidJSON(data) {
		return false
	}
	return checkToken(json.NewDecoder(bytes.NewReader(data)), op)
}

func checkToken(d *json.Decoder, field string) bool {
	value, err := d.Token()
	if err != nil {
		return false
	}
	if maximum, array := bounds[field]; array {
		if value != json.Delim('[') {
			return false
		}
		item := strings.TrimSuffix(field, "s")
		if item == field {
			item = "iriOrID"
		}
		for n := 0; d.More(); n++ {
			if n >= maximum || !checkToken(d, item) {
				return false
			}
		}
		end, err := d.Token()
		return err == nil && end == json.Delim(']')
	}
	if value == nil {
		return field == "actor"
	}
	if s, ok := value.(string); ok {
		if field == "object" {
			return true
		}
		if field == "verifiedProducer" {
			return producerPattern.MatchString(s)
		}
	}
	keys, object := fields[field]
	if !object {
		_, nested := value.(json.Delim)
		return !nested
	}
	if value != json.Delim('{') {
		return false
	}
	remaining := make(map[string]bool, len(keys))
	for _, key := range keys {
		remaining[key] = true
	}
	producer := false
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		if field == "row" && key == "verifiedProducer" && !producer {
			producer = true
		} else if !remaining[key] {
			return false
		}
		delete(remaining, key)
		if !checkToken(d, key) {
			return false
		}
	}
	end, err := d.Token()
	return len(remaining) == 0 && err == nil && end == json.Delim('}')
}
