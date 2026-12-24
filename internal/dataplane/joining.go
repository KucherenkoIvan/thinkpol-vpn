package dataplane

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/path"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// waitingRoom has the requests of the machines at the section's places, in memory
// only: after a restart they connect again, and ask again.
type waitingRoom struct {
	self netmap.WireGuardKey

	mu      sync.Mutex
	section netmap.Section
	kept    map[netmap.NodeID]join.Ask
	changed chan struct{}
}

func newWaitingRoom(self netmap.WireGuardKey) *waitingRoom {
	return &waitingRoom{self: self, kept: make(map[netmap.NodeID]join.Ask), changed: make(chan struct{})}
}

// follow returns the places whose machines get another answer from now on.
func (w *waitingRoom) follow(s netmap.Section) []netmap.NodeID {
	w.mu.Lock()
	defer w.mu.Unlock()
	var decided []netmap.NodeID
	for _, old := range w.section.Places {
		if now, ok := placeOf(&s, old.Node); !ok || now.Declined != old.Declined {
			decided = append(decided, old.Node)
		}
	}
	w.section = s
	for id := range w.kept {
		if p, ok := placeOf(&s, id); !ok || p.Declined {
			delete(w.kept, id)
			w.changedLocked()
		}
	}
	return decided
}

func (w *waitingRoom) changedLocked() {
	close(w.changed)
	w.changed = make(chan struct{})
}

func placeOf(s *netmap.Section, id netmap.NodeID) (netmap.Place, bool) {
	i := slices.IndexFunc(s.Places, func(p netmap.Place) bool { return p.Node == id })
	if i < 0 {
		return netmap.Place{}, false
	}
	return s.Places[i], true
}

// answer goes by the place's id alone, not by from.Place: a machine that has just
// become a node may still be on its old connection.
func (w *waitingRoom) answer(from transport.Identity, body []byte) []byte {
	ask, err := join.DecodeAsk(body)
	if err != nil {
		return nil
	}
	a, ok := w.answerTo(netmap.NodeID(from.Node), ask)
	if !ok {
		return nil
	}
	b, err := a.Encode()
	if err != nil {
		return nil
	}
	return b
}

func (w *waitingRoom) answerTo(id netmap.NodeID, ask join.Ask) (join.Answer, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p, ok := placeOf(&w.section, id)
	switch {
	case !ok:
		return w.answerNodeLocked(id, ask)
	case p.Declined:
		return join.Answer{Outcome: join.Declined}, true
	case !time.Now().Before(p.Until):
		return join.Answer{Outcome: join.Ended}, true
	}
	first, ok := w.kept[id]
	if ok && first.Machine != ask.Machine {
		return join.Answer{Outcome: join.Used}, true
	}
	if !ok {
		w.kept[id] = ask
		w.changedLocked()
	}
	return join.Answer{Outcome: join.Kept}, true
}

// answerNodeLocked: the place's machine is a node now, and connected with the
// link's secret or its new one.
func (w *waitingRoom) answerNodeLocked(id netmap.NodeID, ask join.Ask) (join.Answer, bool) {
	s := &w.section
	i := slices.IndexFunc(s.Peers, func(p netmap.Peer) bool { return p.ID == id })
	if i < 0 {
		return join.Answer{}, false
	}
	p := s.Peers[i]
	if join.MachineTag(p.WireGuardKey) != ask.Machine {
		return join.Answer{Outcome: join.Used}, true
	}
	a := &join.Approval{Node: id, Server: s.Node.ID, ServerKey: w.self, ServerAddresses: []netip.Addr{s.Node.IPv4, s.Node.IPv6}}
	for _, addr := range p.Addresses {
		if addr.Is4() {
			a.IPv4 = netip.PrefixFrom(addr, s.Node.IPv4Network.Bits())
		} else {
			a.IPv6 = netip.PrefixFrom(addr, s.Node.IPv6Network.Bits())
		}
	}
	return join.Answer{Outcome: join.Approved, Approval: a}, true
}

// WaitingRequest is a machine's that waits for the admin at a place.
type WaitingRequest struct {
	Place  netmap.NodeID
	Sealed [join.SealedSize]byte
}

// Waiting's are sorted by place, and its channel is closed once they change (one
// whose place ends goes without that).
func (e *Engine) Waiting() ([]WaitingRequest, <-chan struct{}) {
	w := e.waiting
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]WaitingRequest, 0, len(w.kept))
	for id, ask := range w.kept {
		if p, ok := placeOf(&w.section, id); ok && time.Now().Before(p.Until) {
			out = append(out, WaitingRequest{Place: id, Sealed: ask.Sealed})
		}
	}
	slices.SortFunc(out, func(a, b WaitingRequest) int { return bytes.Compare(a.Place[:], b.Place[:]) })
	return out, w.changed
}

// AskToJoin takes ask to the link's server and stays connected until ctx ends.
// onAnswer gets the answer on each new connection, on a goroutine that must not
// be blocked: the server closes a connection whose answer has changed. After an
// approval end ctx, and dial the server as any node does, with the link's secret.
//
// A secret the server doesn't know gets no answer at all, only a camouflage site
// or silence; opts.OnLinks and its Log tell of connections.
func AskToJoin(ctx context.Context, reg *transport.Registry, l join.Link, ask join.Ask, opts path.Options, onAnswer func(join.Answer)) error {
	ep, _, err := pathEndpoint(l.Server, reg)
	if err != nil {
		return fmt.Errorf("dataplane: the link's server: %w", err)
	}
	opts.Ask = ask.Encode()
	opts.OnAnswer = func(b []byte) {
		if a, err := join.DecodeAnswer(b); err == nil {
			onAnswer(a)
		}
	}
	// Neither id is ever sent: nobody has told the machine its own yet.
	self, server := path.NodeID{1}, path.NodeID{2}
	node, err := path.NewNode(self, opts)
	if err != nil {
		return err
	}
	node.Update(path.Table{Links: []path.Link{{Node: server, Endpoints: []path.Endpoint{ep}}}})
	<-ctx.Done()
	return node.Close()
}
