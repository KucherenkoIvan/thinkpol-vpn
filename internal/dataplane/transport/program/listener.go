package program

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

const (
	acceptQueue = 64
	// listenWaits is short: who listens is held up, and tries again.
	listenWaits = time.Second
	// linksKept is how many of its newest links a peer keeps, so that it can move
	// to a new one before it leaves the old.
	linksKept = 2
)

type accepted struct {
	*link
	peer transport.Identity
}

type listener struct {
	t      *Transport
	client pluginv1.TransportServiceClient
	stream grpc.BidiStreamingClient[pluginv1.ListenRequest, pluginv1.ListenResponse]
	cancel context.CancelFunc
	addr   addr
	table  transport.Peers
	accept *transport.Inbox[accepted]
	served chan struct{} // closed when the program ended its side
	// applied has a value when the program answered with its new table.
	applied chan struct{}

	sendMu sync.Mutex

	mu     sync.Mutex
	lastID uint64
	peers  map[uint64]*listed
}

// listed is one credential of the table, under the id the program knows it by.
type listed struct {
	transport.PeerLink
	links []*link // open, oldest first
}

// Listen's camouflage is the program's own: strangers never reach core.
func (t *Transport) Listen(ctx context.Context, cfg transport.ListenConfig, admission transport.Admission) (transport.Listener, error) {
	starting, stopWaiting := context.WithTimeout(ctx, listenWaits)
	defer stopWaiting()
	client, options, err := t.client(starting)
	if err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(context.Background())
	fail := func(err error) (transport.Listener, error) {
		cancel()
		return nil, fmt.Errorf("transport %s: listen: %w", t.name, err)
	}
	stream, err := client.Listen(sctx)
	if err != nil {
		return fail(said(err))
	}
	ls := &listener{
		t: t, client: client, stream: stream, cancel: cancel, addr: addr{t.name, cfg.Address},
		table: admission.Peers, accept: transport.NewInbox[accepted](acceptQueue), served: make(chan struct{}),
		applied: make(chan struct{}, 1), peers: map[uint64]*listed{},
	}
	links, changed := ls.table.Snapshot()
	ctx, stop := context.WithTimeout(ctx, AnswerWithin)
	defer stop()
	defer context.AfterFunc(ctx, cancel)()
	peers, _ := ls.take(links)
	first := &pluginv1.ListenRequest{Address: cfg.Address, Settings: cfg.Settings, OptionsJson: options, Peers: peers}
	if err := stream.Send(first); err != nil && !errors.Is(err, io.EOF) {
		return fail(said(err))
	}
	if _, err := stream.Recv(); err != nil {
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case errors.Is(err, io.EOF):
			err = errors.New("the program stopped listening at once")
		default:
			err = said(err)
		}
		return fail(err)
	}
	go ls.followPeers(changed)
	go ls.serve()
	return ls, nil
}

// take makes links the table. closeOld ends the links of whoever left it.
func (ls *listener) take(links []transport.PeerLink) (peers []*pluginv1.Peer, closeOld func()) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	old := ls.peers
	ls.peers = make(map[uint64]*listed, len(links))
	out := make([]*pluginv1.Peer, 0, len(links))
	refused := map[uint64]error{}
	for _, pl := range links {
		id, was := idOf(old, pl)
		if err := ls.t.CheckInbound(pl); err != nil {
			if was {
				refused[id] = fmt.Errorf("%w: %w", transport.ErrSettingsRefused, err)
			}
			continue
		}
		if !was {
			ls.lastID++
			id = ls.lastID
		}
		p := &listed{PeerLink: pl}
		if was {
			p.links = old[id].links
			delete(old, id)
		}
		ls.peers[id] = p
		out = append(out, &pluginv1.Peer{Id: id, Credential: pl.Verifier, Settings: pl.Settings})
	}
	return out, func() {
		for id, p := range old {
			why := transport.ErrRevoked
			if refused[id] != nil {
				why = refused[id]
			}
			for _, l := range p.links {
				l.shut(why)
			}
		}
	}
}

func idOf(peers map[uint64]*listed, pl transport.PeerLink) (uint64, bool) {
	for id, p := range peers {
		if p.Peer == pl.Peer && bytes.Equal(p.Verifier, pl.Verifier) {
			return id, true
		}
	}
	return 0, false
}

func (ls *listener) followPeers(changed <-chan struct{}) {
	for {
		select {
		case <-ls.accept.Done():
			return
		case <-changed:
		}
		var links []transport.PeerLink
		links, changed = ls.table.Snapshot()
		peers, closeOld := ls.take(links)
		m := &pluginv1.ListenRequest{Peers: peers}
		ls.sendMu.Lock()
		if !ls.accept.Closed() {
			_ = ls.stream.Send(m) // serve gets the reason of an error
		}
		ls.sendMu.Unlock()
		select {
		case <-ls.applied:
		case <-ls.accept.Done():
		case <-time.After(AnswerWithin):
		}
		closeOld()
	}
}

func (ls *listener) serve() {
	defer close(ls.served)
	for {
		m, err := ls.stream.Recv()
		if err != nil {
			ls.shut(said(err))
			ls.cancel()
			return
		}
		if m.GetPeer() != 0 {
			ls.connected(m.GetPeer(), m.GetLink())
			continue
		}
		select {
		case ls.applied <- struct{}{}:
		default:
		}
	}
}

// connected opens the link a program announced; one of a peer that is gone, or one
// nobody accepts in time, is left for the program to end.
func (ls *listener) connected(peer, id uint64) {
	ls.mu.Lock()
	p := ls.peers[peer]
	ls.mu.Unlock()
	if p == nil {
		return
	}
	l, err := ls.t.start(ls.client, "", &pluginv1.LinkRequest{Link: &pluginv1.LinkRequest_Accept{Accept: id}})
	if err != nil {
		return
	}
	l.onClose = func() { ls.forget(l) }
	ls.mu.Lock()
	p = ls.peers[peer]
	if p == nil || ls.accept.Closed() || !ls.accept.TrySend(accepted{l, p.Peer}) {
		ls.mu.Unlock()
		l.shut(nil)
		return
	}
	p.links = append(p.links, l)
	var superseded []*link
	if n := len(p.links) - linksKept; n > 0 {
		superseded = slices.Clone(p.links[:n])
	}
	ls.mu.Unlock()
	for _, l := range superseded {
		l.shut(transport.ErrSuperseded)
	}
}

func (ls *listener) forget(l *link) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, p := range ls.peers {
		p.links = slices.DeleteFunc(p.links, func(o *link) bool { return o == l })
	}
}

func (ls *listener) Accept(ctx context.Context) (transport.Link, transport.Identity, error) {
	a, err := ls.accept.Recv(ctx)
	if err != nil {
		return nil, transport.Identity{}, err
	}
	return a.link, a.peer, nil
}

func (ls *listener) Addr() net.Addr { return ls.addr }

// Close gives the program a second to free its address.
func (ls *listener) Close() error {
	ls.shut(nil)
	ls.sendMu.Lock()
	_ = ls.stream.CloseSend()
	ls.sendMu.Unlock()
	select {
	case <-ls.served:
	case <-time.After(time.Second):
	}
	ls.cancel()
	return nil
}

func (ls *listener) shut(cause error) {
	ls.accept.Close(cause)
	ls.mu.Lock()
	var open []*link
	for _, p := range ls.peers {
		open = append(open, p.links...)
	}
	ls.mu.Unlock()
	for _, l := range open {
		l.shut(nil)
	}
}
