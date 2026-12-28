//go:build linux && !android

package supervisor

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
)

// GateOptions are a device's gate's, whose one space the process that runs it serves
// itself.
type GateOptions struct {
	Space            transport.SpaceID
	Transports       *transport.Registry
	TransportOptions map[string]json.RawMessage
	// Confine confines GateUID to r, by the physical network alone, or with nil takes that
	// away. It is called before a gate starts, every few seconds while one runs, and with
	// nil once none does.
	Confine func(r *firewall.Reach) error
	Log     *slog.Logger
}

// DeviceGate runs a device's gate while it has listeners. None of its methods but Close
// waits for the gate.
type DeviceGate struct {
	host  *gateHost
	space transport.SpaceID
}

// NewDeviceGate has tell given the ends of the sockets to each gate that starts.
func NewDeviceGate(o GateOptions, tell func(ipc.Message) error) (*DeviceGate, error) {
	opts, err := Options{Transports: o.Transports, TransportOptions: o.TransportOptions, Log: o.Log}.withDefaults()
	if err != nil {
		return nil, err
	}
	d := &DeviceGate{space: o.Space}
	d.host = newGateHost(opts, o.Confine, func() error {
		_, err := d.host.connect(o.Space, nil, tell)
		return err
	})
	go d.logRefused()
	return d, nil
}

// Set returns the listeners as [worker.OwnGate] takes them. One that can't be opened is
// logged, and tried again while it is wanted.
func (d *DeviceGate) Set(ls []Listener, inbound map[string][]transport.PeerLink) []ipc.Listener {
	good := make([]Listener, 0, len(ls))
	for _, l := range ls {
		if err := addReach(new(firewall.Reach), d.host.opts.Transports, l); err != nil {
			d.host.log.Warn("a listener can't be", "transport", l.Transport, "address", l.Address, "err", err)
			continue
		}
		good = append(good, l)
	}
	d.host.setLinks(map[transport.SpaceID]map[string][]transport.PeerLink{d.space: inbound})
	d.host.setListeners(good)
	return d.host.workerListeners(d.space)
}

// Close returns once the gate has ended and its rules are gone.
func (d *DeviceGate) Close() { d.host.close() }

func (d *DeviceGate) logRefused() {
	last := ""
	for {
		select {
		case <-d.host.done:
			return
		case <-d.host.heard:
		}
		_, err := d.host.refused()
		if now := fmt.Sprint(err); err != nil && now != last {
			d.host.log.Warn("others can't come in, trying again", "err", err)
			last = now
		} else if err == nil {
			last = ""
		}
	}
}
