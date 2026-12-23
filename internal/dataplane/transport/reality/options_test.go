package reality

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// Configure takes reality's options object: each key bounded, a key left
// out as New built it, a refusal an *OptionError naming the key. With no
// setting a link coalesces.
func TestConfigureTakesRealitysOptions(t *testing.T) {
	tr := New(Options{ConnectTimeout: 4 * time.Second, NotSentLowat: 8192})
	if err := tr.Configure(json.RawMessage(`{"connect_timeout": "3s", "unsent_limit_bytes": 65536, "loss_threshold_percent": 7.5, "coalesce": false}`)); err != nil {
		t.Fatal(err)
	}
	if n, auto := tr.NotSent(); tr.connect != 3*time.Second || n != 65536 || auto || tr.lossThreshold != 0.075 || tr.coalesce {
		t.Errorf("connect %v, unsent %d %v, loss %v, coalesce %v", tr.connect, n, auto, tr.lossThreshold, tr.coalesce)
	}
	// A later Configure leaves what it doesn't name.
	for _, coalesce := range []bool{false, true} {
		options := map[bool]string{false: `{}`, true: `{"coalesce": true}`}[coalesce]
		if err := tr.Configure(json.RawMessage(options)); err != nil {
			t.Fatal(err)
		}
		if n, auto := tr.NotSent(); tr.connect != 3*time.Second || n != 65536 || auto || tr.lossThreshold != 0.075 || tr.coalesce != coalesce {
			t.Errorf("then %s: connect %v, unsent %d %v, loss %v, coalesce %v", options, tr.connect, n, auto, tr.lossThreshold, tr.coalesce)
		}
	}
	for _, empty := range []string{"", "{}"} {
		tr := New(Options{ConnectTimeout: 4 * time.Second, NotSentLowat: 8192})
		if err := tr.Configure(json.RawMessage(empty)); err != nil {
			t.Fatal(err)
		}
		if n, auto := tr.NotSent(); tr.connect != 4*time.Second || n != 8192 || auto || tr.lossThreshold != 0 || !tr.coalesce {
			t.Errorf("%q: connect %v, unsent %d %v, loss %v, coalesce %v", empty, tr.connect, n, auto, tr.lossThreshold, tr.coalesce)
		}
	}
	if err := tr.Configure(json.RawMessage(`{"unsent_limit_bytes": 0}`)); err != nil {
		t.Fatal(err)
	}
	if n, auto := tr.NotSent(); n != 0 || auto {
		t.Errorf("unsent 0: %d %v", n, auto)
	}
	for options, key := range map[string]string{
		`{"connect_timeout": "499ms"}`:     "connect_timeout",
		`{"connect_timeout": "6s"}`:        "connect_timeout",
		`{"connect_timeout": 2}`:           "connect_timeout",
		`{"unsent_limit_bytes": 4095}`:     "unsent_limit_bytes",
		`{"unsent_limit_bytes": 4194305}`:  "unsent_limit_bytes",
		`{"unsent_limit_bytes": "max"}`:    "unsent_limit_bytes",
		`{"unsent_limit_bytes": 16384.5}`:  "unsent_limit_bytes",
		`{"loss_threshold_percent": 0.4}`:  "loss_threshold_percent",
		`{"loss_threshold_percent": 50.1}`: "loss_threshold_percent",
		`{"coalesce": "yes"}`:              "coalesce",
		`{"redial_loss_threshold": 4}`:     "redial_loss_threshold",
		`{"loss_threshold_percent": null}`: "loss_threshold_percent",
	} {
		err := New(Options{}).Configure(json.RawMessage(options))
		var oe *transport.OptionError
		if !errors.As(err, &oe) || oe.Key != key {
			t.Errorf("%s: %v, want an option error on %s", options, err, key)
		}
	}
	if err := New(Options{}).Configure(json.RawMessage(`[]`)); err == nil || !strings.Contains(err.Error(), "JSON object") {
		t.Errorf("a list: %v", err)
	}
}
