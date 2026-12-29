// Package programtest has a transport plugin for tests, in their process or in a program of
// its own: it can refuse to have its links suspended, and says when one is.
package programtest

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"

	"google.golang.org/grpc"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

// Plugin carries its links over another transport's.
type Plugin struct {
	pluginv1.UnimplementedTransportServiceServer
	Over transport.Transport
	// OnSuspend is called when thinkpol says that a link is suspended.
	OnSuspend func(dialed bool)

	mu      sync.Mutex
	refuses bool
	dialed  map[*call]bool
	last    uint64
	waiting map[uint64]transport.Link // accepted, not yet taken by a Link call
}

type call struct {
	stream grpc.BidiStreamingServer[pluginv1.LinkRequest, pluginv1.LinkResponse]
	mu     sync.Mutex // of sending
}

func (c *call) send(m *pluginv1.LinkResponse) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stream.Send(m)
}

// Refuse has every link that was or will be dialed say that it can't be suspended, or that
// it can. What a link carries after it returns comes behind that word.
func (p *Plugin) Refuse(refuse bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuses = refuse
	for c := range p.dialed {
		_ = c.send(&pluginv1.LinkResponse{MaySuspend: new(!refuse)})
	}
}

func (p *Plugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "refuses", Version: "1"}, nil
}

func (p *Plugin) Link(stream grpc.BidiStreamingServer[pluginv1.LinkRequest, pluginv1.LinkResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	c, d := &call{stream: stream}, first.GetDial()
	var l transport.Link
	if d != nil {
		if l, err = p.Over.Dialer().Dial(stream.Context(), d.GetAddress(), transport.DialConfig{Credential: d.GetCredential()}); err != nil {
			return err
		}
	} else if l = p.take(first.GetAccept()); l == nil {
		return errors.New("no such link waits")
	}
	defer func() { _ = l.Close() }()
	if err := p.opened(c, d != nil); err != nil {
		return err
	}
	defer p.closed(c)
	go func() {
		defer func() { _ = l.Close() }()
		for {
			m, err := stream.Recv()
			if err != nil {
				return
			}
			for _, packet := range m.GetPackets() {
				_ = l.WritePacket(packet)
			}
			if m.GetSuspended() && p.OnSuspend != nil {
				p.OnSuspend(d != nil)
			}
		}
	}()
	buf := make([]byte, transport.MaxPacketSize)
	for {
		n, err := l.ReadPacket(buf)
		if errors.Is(err, transport.ErrSuperseded) || errors.Is(err, transport.ErrRevoked) {
			<-stream.Context().Done() // thinkpol closes it too, and knows why
		}
		if err != nil {
			return err
		}
		if err := c.send(&pluginv1.LinkResponse{Packets: [][]byte{buf[:n]}}); err != nil {
			return err
		}
	}
}

func (p *Plugin) opened(c *call, dialed bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	open := &pluginv1.LinkResponse{}
	if dialed {
		if p.dialed == nil {
			p.dialed = map[*call]bool{}
		}
		p.dialed[c] = true
		if p.refuses {
			open.MaySuspend = new(false)
		}
	}
	return c.send(open)
}

func (p *Plugin) closed(c *call) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.dialed, c)
}

func (p *Plugin) take(id uint64) transport.Link {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.waiting[id]
	delete(p.waiting, id)
	return l
}

func (p *Plugin) wait(l transport.Link) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waiting == nil {
		p.waiting = map[uint64]transport.Link{}
	}
	p.last++
	p.waiting[p.last] = l
	return p.last
}

func (p *Plugin) Listen(stream grpc.BidiStreamingServer[pluginv1.ListenRequest, pluginv1.ListenResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	table := transport.NewPeerTable(peers(first)...)
	l, err := p.Over.Listen(stream.Context(), transport.ListenConfig{Address: first.GetAddress()}, transport.Admission{Peers: table})
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err := stream.Send(&pluginv1.ListenResponse{}); err != nil {
		return err
	}
	go func() {
		for {
			link, peer, err := l.Accept(stream.Context())
			if err != nil {
				return
			}
			_ = stream.Send(&pluginv1.ListenResponse{Peer: binary.BigEndian.Uint64(peer.Node[:]), Link: p.wait(link)})
		}
	}()
	for {
		m, err := stream.Recv()
		if err != nil { // thinkpol is done listening
			return nil //nolint:nilerr // see above
		}
		table.Set(peers(m))
	}
}

func peers(m *pluginv1.ListenRequest) []transport.PeerLink {
	var out []transport.PeerLink
	for _, p := range m.GetPeers() {
		pl := transport.PeerLink{Verifier: p.GetCredential()}
		binary.BigEndian.PutUint64(pl.Peer.Node[:], p.GetId())
		out = append(out, pl)
	}
	return out
}
