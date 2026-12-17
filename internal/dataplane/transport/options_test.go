package transport_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// DecodeOptions reads an options object into pointer fields, leaving out
// what the object leaves out, and refuses an unknown key, a null or a
// wrong type with an *OptionError naming the key.
func TestDecodeOptions(t *testing.T) {
	type opts struct {
		A *int    `json:"a"`
		B *string `json:"b"`
	}
	var o opts
	if err := transport.DecodeOptions(json.RawMessage(`{"a": 3}`), &o); err != nil || o.A == nil || *o.A != 3 || o.B != nil {
		t.Fatalf("%+v, %v", o, err)
	}
	for raw, key := range map[string]string{`{"c": 1}`: "c", `{"a": null}`: "a", `{"a": "3"}`: "a", `{"b": 3}`: "b"} {
		var oe *transport.OptionError
		if err := transport.DecodeOptions(json.RawMessage(raw), &opts{}); !errors.As(err, &oe) || oe.Key != key {
			t.Errorf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{`[]`, `3`, `null`} {
		if err := transport.DecodeOptions(json.RawMessage(raw), &opts{}); err == nil || !strings.Contains(err.Error(), "JSON object") {
			t.Errorf("%s: %v", raw, err)
		}
	}
}
