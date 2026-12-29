package wire

import "testing"

func TestUnicodeEscapes(t *testing.T) {
	for _, raw := range []string{`"\uD83C\uDF19"`, `"\\ud800"`, `"é\n\u00e9"`, `{"message":"東京"}`} {
		if !ValidJSON([]byte(raw)) {
			t.Error("valid JSON string rejected", raw)
		}
	}
	for _, raw := range []string{`"\uD800"`, `"\uDF19"`, `"\uD800\u0061"`, `"\uD800\\uDF19"`, `"\u"`, "\"\xff\""} {
		if ValidJSON([]byte(raw)) {
			t.Error("invalid JSON string accepted")
		}
	}
}
