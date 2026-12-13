package reality

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// dialTimeout is the path layer's bound on a whole dial
// (path.DefaultDialTimeout): a connect bound at or past it would never
// retry.
const dialTimeout = 6 * time.Second

// MaxNotSentLowat is the largest unsent_limit_bytes: past 4 MiB the bound
// holds seconds at the rates it is for. MinNotSentLowat is the smallest
// but 0: below a few segments every write waits on the kernel.
const (
	MinNotSentLowat = 4096
	MaxNotSentLowat = 4 << 20
)

// DefaultLossThresholdPercent is loss_threshold_percent's default.
const DefaultLossThresholdPercent = 4

// options is reality's options object (transports.reality.options).
type options struct {
	// ConnectTimeout bounds each TCP connect of a dial, 500ms to under
	// the dial's own timeout (Options.ConnectTimeout).
	ConnectTimeout *string `json:"connect_timeout"`
	// UnsentLimitBytes is "auto" or a whole number of bytes, 0 for the
	// kernel's default (Options.NotSentLowat, NotSentAuto).
	UnsentLimitBytes *json.RawMessage `json:"unsent_limit_bytes"`
	// LossThresholdPercent is the share of bytes resent, in percent,
	// that makes a loss window lossy: 0.5 to 50.
	LossThresholdPercent *float64 `json:"loss_threshold_percent"`
	// Coalesce writes queued frames as full records: checked here, read
	// by no one until TP-304's record-size gate.
	Coalesce *bool `json:"coalesce"`
}

// Configure implements transport.Transport. It starts from the
// transport as it is, so a key left out changes nothing: New's Options
// (connect_timeout from ConnectTimeout, unsent_limit_bytes from
// NotSentLowat and NotSentAuto), else the defaults, connect_timeout 2s,
// loss_threshold_percent 4 and coalesce false. The node builds its
// transports with unsent_limit_bytes "auto", its default.
func (t *Transport) Configure(raw json.RawMessage) error {
	var o options
	if err := transport.DecodeOptions(raw, &o); err != nil {
		return err
	}
	connect := t.connect
	if o.ConnectTimeout != nil {
		d, err := time.ParseDuration(*o.ConnectTimeout)
		if err != nil || d < 500*time.Millisecond || d >= dialTimeout {
			return &transport.OptionError{Key: "connect_timeout", Err: fmt.Errorf("%q: want a duration from 500ms to under %v", *o.ConnectTimeout, dialTimeout)}
		}
		connect = d
	}
	notSent, auto := t.notSent, t.notSentAuto
	if o.UnsentLimitBytes != nil {
		var err error
		if notSent, auto, err = unsentLimit(*o.UnsentLimitBytes); err != nil {
			return &transport.OptionError{Key: "unsent_limit_bytes", Err: err}
		}
	}
	loss := t.LossThreshold() * 100
	if o.LossThresholdPercent != nil {
		loss = *o.LossThresholdPercent
		if !(loss >= 0.5 && loss <= 50) {
			return &transport.OptionError{Key: "loss_threshold_percent", Err: fmt.Errorf("%v: want 0.5 to 50", loss)}
		}
	}
	t.connect, t.notSent, t.notSentAuto, t.lossThreshold = connect, notSent, auto, loss/100
	return nil
}

// unsentLimit reads unsent_limit_bytes: "auto", or 0 (the kernel's), or
// MinNotSentLowat to MaxNotSentLowat bytes.
func unsentLimit(raw json.RawMessage) (n int, auto bool, err error) {
	want := fmt.Errorf("%s: want \"auto\", %d to %d bytes, or 0 for the kernel's default", raw, MinNotSentLowat, MaxNotSentLowat)
	if bytes.HasPrefix(raw, []byte(`"`)) {
		var s string
		if json.Unmarshal(raw, &s) != nil || s != "auto" {
			return 0, false, want
		}
		return 0, true, nil
	}
	n, err = strconv.Atoi(string(raw))
	if err != nil || n != 0 && (n < MinNotSentLowat || n > MaxNotSentLowat) {
		return 0, false, want
	}
	return n, false, nil
}

// LossThreshold is the loss_threshold_percent option as a share of bytes
// (0.04 for 4 %). A stopgap until link health's H3b removes the path
// layer's judge: the node gives it to that judge (path.LossRedial's
// Threshold), so the plugin and the judge read loss alike.
func (t *Transport) LossThreshold() float64 {
	if t.lossThreshold == 0 {
		return DefaultLossThresholdPercent / 100.0
	}
	return t.lossThreshold
}
