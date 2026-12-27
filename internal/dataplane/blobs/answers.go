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

// What a server answers besides direct ways.
var (
	AnswerBlobs = Answer{requestMagic, (*Service).serveBlob}
	AnswerMaps  = Answer{mapMagic, (*Service).serveMap}
	AnswerNews  = Answer{watchMagic, (*Service).serveWatch}
)

// AnswerDirect answers a peer that asks for a direct way.
func AnswerDirect(answer func(ctx context.Context, from netmap.NodeID, r DirectRequest) ([]netip.AddrPort, error)) Answer {
	return Answer{directMagic, func(s *Service, ctx context.Context, q *question) { s.serveDirect(ctx, q, answer) }}
}

type question struct {
	conn   net.Conn
	head   [requestSize]byte
	remote netip.Addr
	peer   string
	// release gives the question's place among the transfers back early.
	release func()
}

func (s *Service) answers(kind [3]byte) bool {
	_, ok := s.answer[kind]
	return ok
}
