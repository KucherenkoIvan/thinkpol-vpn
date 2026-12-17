package udp

import (
	"encoding/json"
	"fmt"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// MinSendMTU is the smallest max_send_mtu: the overlay's own minimum
// (dataplane.MinLinkMTU), which an unshaped link leaves at it.
const MinSendMTU = 756

// options is udp's options object (transports.udp.options).
type options struct {
	// MaxSendMTU caps the network MTU this node's udp links assume for
	// what they send (the map's, else DefaultLinkMTU), never raising it, in
	// IPv6 terms (an IPv4 path MTU plus 20): 0 for none, else MinSendMTU to 65535.
	MaxSendMTU *int `json:"max_send_mtu"`
}

// Configure implements transport.Transport.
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

// MaxSendMTU implements transport.SendMTULimiter: the max_send_mtu option.
func (t *Transport) MaxSendMTU() int { return t.maxSendMTU }
