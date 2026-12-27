package meeting

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/direct"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// moreAfter is longer than the far end takes to answer: then it listens elsewhere.
const moreAfter = 5 * time.Second

var errNoBoards = errors.New("meeting: no boards")

// Ask leaves r for peer at the boards, in their order, and returns its answer.
func Ask(ctx context.Context, boards []Board, own netmap.WireGuardPrivateKey, peer netmap.WireGuardKey, r direct.Request) (direct.Answer, error) {
	k, err := requestKeys(own, peer, own.Public(), peer)
	if err != nil {
		return direct.Answer{}, err
	}
	now := time.Now()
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
