package udp

import (
	"encoding/json"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// MinSendMTU leaves an unshaped link's overlay at its own minimum
// (dataplane.MinLinkMTU).
const MinSendMTU = 756

type options struct {
	// MaxSendMTU caps the network MTU this node's links assume for what they
	// send, never raising it, in IPv6 terms (an IPv4 path MTU plus 20). 0 is no
	// cap.
	MaxSendMTU *int `json:"max_send_mtu"`
}

func (t *Transport) Configure(raw json.RawMessage) error {
	var o options
	if err := transport.DecodeOptions(raw, &o); err != nil {
		return err
	}
	mtu := 0
	if o.MaxSendMTU != nil {
		mtu = *o.MaxSendMTU
		if mtu != 0 && (mtu < MinSendMTU || mtu > 65535) {
			return &transport.OptionError{Key: "max_send_mtu", Err: fmt.Errorf("%d: want %d to 65535, or 0 for no cap", mtu, MinSendMTU)}
		}
	}
	t.maxSendMTU = mtu
	return nil
}

func (t *Transport) MaxSendMTU() int { return t.maxSendMTU }
