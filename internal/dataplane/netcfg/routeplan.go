//go:build darwin || windows || (linux && !android)

package netcfg

import (
	"context"
	"fmt"
	"net/netip"
)

// osRoute is a route in an OS's own form; K is what makes two of them the same
// route there.
type osRoute[K comparable] interface {
	key() K
	String() string
}

// routeOps are one OS's way to carry a routePlan out. Each logs its inverse in
// u.
type routeOps[R any] interface {
	addRoute(r Route, want R, u *undoLog) error
	// changeRoute changes cur to want in place. Where it fails, the plan
	// deletes and adds instead.
	changeRoute(cur, want R, u *undoLog) error
	delRoute(cur R, u *undoLog) error
}

// routePlan is what one Apply wants of the routes, decided against what the OS
// holds (macOS and Windows: Linux finds its own by their protocol).
type routePlan[K comparable, R osRoute[K]] struct {
	routes  []Route
	wants   []R
	desired map[K]bool
	have    map[K]R
	// ours is decided as of before this Apply.
	ours func(R) bool
}

// planRoutes finds conflicts before anything is changed.
func planRoutes[K comparable, R osRoute[K]](routes []Route, have map[K]R, ours func(R) bool, toOS func(Route) (R, error)) (routePlan[K, R], error) {
	p := routePlan[K, R]{routes: routes, wants: make([]R, len(routes)), desired: make(map[K]bool, len(routes)), have: have, ours: ours}
	for i, r := range routes {
		want, err := toOS(r)
		if err != nil {
			return p, err
		}
		if p.desired[want.key()] {
			return p, fmt.Errorf("netcfg: route %v: another route has the same destination", r)
		}
		p.desired[want.key()], p.wants[i] = true, want
	}
	for i, r := range routes {
		if cur, ok := have[p.wants[i].key()]; ok && !ours(cur) {
			return p, fmt.Errorf("%w: route %v: another owner's or a foreign route has the same destination (%v)", ErrConflict, r, cur)
		}
	}
	return p, nil
}

func (p routePlan[K, R]) carryOut(ctx context.Context, ops routeOps[R], same func(cur, want R) bool, u *undoLog) error {
	for i, r := range p.routes {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := p.wants[i]
		if cur, ok := p.have[want.key()]; ok {
			if same(cur, want) || ops.changeRoute(cur, want, u) == nil {
				continue
			}
			if err := ops.delRoute(cur, u); err != nil {
				return err
			}
		}
		if err := ops.addRoute(r, want, u); err != nil {
			return err
		}
	}
	// Dropped from the config, or a dead predecessor's leftovers.
	for k, cur := range p.have {
		if p.desired[k] || !p.ours(cur) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ops.delRoute(cur, u); err != nil {
			return err
		}
	}
	return nil
}

func comparePrefixes(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}
