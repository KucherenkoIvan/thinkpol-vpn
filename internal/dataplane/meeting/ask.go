package meeting

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
)

// moreAfter is longer than the far end takes to answer: then it listens elsewhere.
const moreAfter = 5 * time.Second

var errNoBoards = errors.New("meeting: no boards")

// Ready: whether anybody answers shows only at the boards.
func (m *Meeting) Ready(peer netip.Addr) bool {
	p := m.plan()
	_, ok := p.at(peer)
	return ok && len(p.Boards) > 0
}

// Ask leaves r for peer at the boards, in their order, and returns its answer.
func (m *Meeting) Ask(ctx context.Context, peer netip.Addr, r direct.Request) (direct.Answer, error) {
	plan := m.plan()
	to, ok := plan.at(peer)
	if !ok {
		return direct.Answer{}, fmt.Errorf("meeting: %v is no peer", peer)
	}
	k, err := requestKeys(m.own, to.Key, m.own.Public(), to.Key)
	if err != nil {
		return direct.Answer{}, err
	}
	boards, now := plan.Boards, time.Now()
	a := asking{
		name: k.nameAt(now), note: k.sealNote(note{kind: request, at: now, secret: r.Secret, addrs: r.Addrs}),
		keys: k.answerKeys(r.Secret), answer: make(chan direct.Answer, len(boards)),
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	failed := make(chan error, len(boards))
	running, err := 0, errNoBoards
	start := func(n int) {
		for _, b := range boards[:min(n, len(boards))] {
			running++
			go func() { failed <- a.at(ctx, b) }()
		}
		boards = boards[min(n, len(boards)):]
	}
	start(atOnce)
	more := time.NewTicker(moreAfter)
	defer more.Stop()
	for running > 0 {
		select {
		case far := <-a.answer:
			return far, nil
		case err = <-failed:
			running--
			start(1)
		case <-more.C:
			start(atOnce)
		case <-ctx.Done():
			return direct.Answer{}, fmt.Errorf("meeting: nobody answered at %d boards: %w", running, ctx.Err())
		}
	}
	return direct.Answer{}, err
}

type asking struct {
	name   string
	note   []byte
	keys   keys // the answer's
	answer chan direct.Answer
}

func (a *asking) at(ctx context.Context, b Board) error {
	c, err := open(ctx, b)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := errors.Join(c.Listen([]string{a.keys.answerName()}), c.Post(a.name, a.note)); err != nil {
		return err
	}
	for {
		sealed, err := c.Read()
		if err != nil {
			return fmt.Errorf("meeting: %v: %w", b, err)
		}
		if n, ok := a.keys.openNote(sealed); ok && n.kind == answer {
			a.answer <- direct.Answer{Addrs: slices.Clip(n.addrs)}
			<-ctx.Done() // Ask returns
			return nil
		}
	}
}
