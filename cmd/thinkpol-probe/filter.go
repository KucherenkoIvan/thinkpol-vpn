package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// slots is how many firewall filters the probe has names for. Cleanup removes
// every one of them, so a filter outside them could be left behind.
const slots = 32

// A filter in the Windows firewall as the probe may add one. It has no way to say
// "persistent": whatever a crash leaves, a restart removes.
type filter struct {
	slot      int
	block     bool
	weight    uint64
	transport bool // judged per packet, not once per connection

	// Whose traffic. Every filter needs one of these three.
	program   bool  // the probe's own
	dnsClient bool  // Windows' DNS client, and only its queries to the probe's own server
	flow      *flow // one connection of the probe's

	to           []netip.Addr // empty: anywhere
	exceptGroups bool         // unicast and broadcast destinations, not multicast
}

type flow struct {
	protocol  uint8
	localPort uint16
	server    netip.AddrPort
}

// dnsServer is where the probe's own name server listens: on this machine alone.
var dnsServer = netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 54}), 53)

// check refuses a filter that could touch another program's traffic or outlive its
// cleanup.
func (f filter) check(static bool) error {
	if f.slot < 0 || f.slot >= slots {
		return fmt.Errorf("slot %d is not one that cleanup removes", f.slot)
	}
	switch {
	case f.program:
		return nil
	case static:
		return errors.New("a filter that outlives the probe may only name the probe's own program")
	case f.dnsClient:
		if len(f.to) != 1 || f.to[0] != dnsServer.Addr() {
			return errors.New("the DNS client may only be kept from the probe's own name server")
		}
		return nil
	case f.flow != nil:
		if f.flow.protocol == 0 || f.flow.localPort == 0 || !f.flow.server.IsValid() || f.flow.server.Port() == 0 {
			return errors.New("not one connection")
		}
		return nil
	}
	return errors.New("it names nobody, so it would apply to every program")
}

// step is one thing cleanup undoes.
type step struct {
	what string
	undo func() error
}

// undoAll goes on past a step that fails, or panics, and says what may be left.
func undoAll(steps []step) error {
	var left []string
	for _, s := range steps {
		if err := attempt(s.undo); err != nil {
			left = append(left, fmt.Sprintf("%s: %v", s.what, err))
		}
	}
	if left == nil {
		return nil
	}
	return errors.New(strings.Join(left, "\n"))
}

func attempt(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return f()
}
