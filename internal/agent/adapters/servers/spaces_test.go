package servers

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/memory"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/p2p"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// A worker dials its links' endpoints, and with p2p links those outside the space that help
// them open (domain.OutsideOf): each once, a Nostr relay by TCP.
func TestAWorkerMayDialWhoHelpsItsP2PLinks(t *testing.T) {
	reg, err := transport.NewRegistry(memory.NewNetwork(memory.Datagram), p2p.New(p2p.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	server, stun, relay := netip.MustParseAddrPort("192.0.2.1:443"), netip.MustParseAddrPort("198.51.100.1:3478"), netip.MustParseAddrPort("198.51.100.2:443")
	s := netmap.Section{
		Links:   []netmap.Link{{Peer: netmap.NodeID{1}, Endpoints: []netmap.Endpoint{{Transport: memory.Name, Address: server, Credential: []byte("x")}}}},
		Outside: netmap.Outside{STUN: []netip.AddrPort{stun}, NostrRelays: []netmap.NostrRelay{{URL: "wss://a.example.net", Address: relay}, {URL: "wss://b.example.net", Address: relay}}},
	}
	want := []supervisor.Dial{{Address: server, Network: "udp"}}
	if got := workerDials(s, reg, false); !slices.Equal(got, want) {
		t.Errorf("without a p2p link: %+v, want %+v", got, want)
	}
	s.Inbound = []netmap.InboundLink{{Peer: netmap.NodeID{2}, Transport: p2p.Name}}
	want = append(want, supervisor.Dial{Address: stun, Network: "udp"}, supervisor.Dial{Address: relay, Network: "tcp"})
	if got := workerDials(s, reg, false); !slices.Equal(got, want) {
		t.Errorf("with one: %+v, want %+v", got, want)
	}
}

type oneWorker struct {
	Supervisor
	supervisor.WorkerInfo
}

func (o oneWorker) Workers() []supervisor.WorkerInfo     { return []supervisor.WorkerInfo{o.WorkerInfo} }
func (oneWorker) Report(netmap.SpaceID) ([]byte, error) { return nil, nil }

// The error's text may quote the map.
func TestTheStatusSaysWhyAWorkerEndedByItsCode(t *testing.T) {
	got := Reporter{Of: oneWorker{WorkerInfo: supervisor.WorkerInfo{LastExit: "start: no such file", LastExitReason: supervisor.ExitSpawnFailed}}}.Workers()
	if len(got) != 1 || got[0].LastExit != string(supervisor.ExitSpawnFailed) {
		t.Errorf("workers %+v", got)
	}
}
