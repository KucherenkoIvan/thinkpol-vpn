package ports

import (
	"context"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// JoinRepository keeps a joining over restarts, and makes the machine a node.
type JoinRepository interface {
	Save(j *domain.Joining) error
	// OutsideSpace is false once the machine is a node, by a joining or by hand.
	OutsideSpace() bool
	// StopJoin leaves nothing of a joining but what Stopped returns until the next Save: nil
	// is none.
	StopJoin() error
	Stopped() *domain.JoinRecord
	// Transports are those config.json allows, nil without a config.json.
	Transports() []string
	// MakeNode writes the map last: until it is there a restart goes on joining, and from
	// then on the machine is a node. One that is a node already has another space then.
	MakeNode(j *domain.Joining, node netmap.NodeID, m *netmap.Map) error
}

// SpaceRepository is what makes the machine a node.
type SpaceRepository interface {
	// Leave makes it none, wholly or, with an error, not at all.
	Leave() error
}

// SpacesRepository has the spaces that aren't active.
type SpacesRepository interface {
	// Activate has the next start go on in one.
	Activate(id netmap.SpaceID) error
	// LeaveOther removes all of one. After an error some of it may be gone.
	LeaveOther(id netmap.SpaceID) error
}

// JoinNews is either how a dial to the server went or, not nil, its answer.
type JoinNews struct {
	Failed, Refused bool
	Answer          *join.Answer
}

// JoinServer is the one a join link names. What its errors say may be logged.
type JoinServer interface {
	// Ask asks it, over and over, until ctx ends or it can't go on. If ctx ends
	// for [join.ErrWithdrawn] it takes the join request back.
	Ask(ctx context.Context, link join.Link, r domain.JoinRecord, news chan<- JoinNews) error
	// Code is what the member and the admin compare.
	Code(link join.Link, r domain.JoinRecord) string
	// FirstMap fetches the map from it, verified: the server isn't trusted with it. failed
	// hears of each try that brought none, over a link that is up or without.
	FirstMap(ctx context.Context, link join.Link, r domain.JoinRecord, a join.Approval, failed func(linked bool)) (*netmap.Map, error)
}
