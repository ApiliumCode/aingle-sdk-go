// Package wire contains strict JSON validation shared by Studio clients.
package wire

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// ValidJSON rejects malformed UTF-8 and unpaired escaped surrogates.
func ValidJSON(b []byte) bool {
	return utf8.Valid(b) && json.Valid(b) && pairedEscapes(b)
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
