package blobs

import (
	"context"
	"net"
	"net/netip"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Answer is how a node answers one kind of question.
type Answer struct {
	kind  [3]byte // the request's first bytes
	serve func(s *Service, ctx context.Context, q *question)
}

// What a server answers besides p2p links.
var (
	AnswerBlobs = Answer{requestMagic, (*Service).serveBlob}
	AnswerMaps  = Answer{mapMagic, (*Service).serveMap}
)

// AnswerNews answers the admin app's question. now makes a record of how things are at this
// moment, or gives nil: this node keeps no telemetry.
func AnswerNews(now func() []byte) Answer {
	return Answer{watchMagic, func(s *Service, ctx context.Context, q *question) { s.serveWatch(ctx, q, now) }}
}

// AnswerP2P answers a peer that asks for a p2p link.
func AnswerP2P(answer func(ctx context.Context, from netmap.NodeID, r P2PRequest) ([]netip.AddrPort, error)) Answer {
	return Answer{p2pMagic, func(s *Service, ctx context.Context, q *question) { s.serveP2P(ctx, q, answer) }}
}

type question struct {
	conn   net.Conn
	head   [requestSize]byte
	remote netip.Addr
	peer   string
	// release gives the question's place among the transfers back early.
	release func()
}
