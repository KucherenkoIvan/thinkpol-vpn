package reality

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Configure sets the transport's options from its options object
// (transports.reality.options), before it dials or listens; a key left
// out changes nothing. Only coalesce so far: write queued frames as full
// records (link.WriteFrame), false by default.
func (t *Transport) Configure(options json.RawMessage) error {
	if len(options) == 0 {
		return nil
	}
	o := struct {
		Coalesce *bool `json:"coalesce"`
	}{}
	dec := json.NewDecoder(bytes.NewReader(options))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		return fmt.Errorf("reality: options: %w", err)
	}
	if o.Coalesce != nil {
		t.coalesce = *o.Coalesce
	}
	return nil
}
