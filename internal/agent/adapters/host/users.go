package host

import (
	"context"
	"log/slog"
	"slices"
	"sync"
)

// Users lets the users that the transports' programs run as go around the tunnel, through the
// firewall and by the route table, while there is one.
type Users struct {
	dev *Device
	// around is whether there is a tunnel to go around: not while the overlay
	// alone is routed.
	around func() bool

	mu      sync.Mutex
	running []uint32
	routes  *routeTable
}

func NewUsers(dev *Device, around func() bool) *Users { return &Users{dev: dev, around: around} }

// Pass may be called by any goroutine.
func (u *Users) Pass(ctx context.Context, uid uint32, on bool, log *slog.Logger) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	running := slices.DeleteFunc(slices.Clone(u.running), func(o uint32) bool { return o == uid })
	if on {
		running = append(running, uid)
		slices.Sort(running)
	}
	u.running = running
	if u.routes != nil {
		if err := u.routes.SetUsers(context.WithoutCancel(ctx), running); err != nil {
			log.Warn("the route table takes a transport's program later", "err", err) // it keeps trying
		}
	}
	return u.letOut()
}

func (u *Users) letOut() error {
	if !u.around() {
		return nil // the firewall forgets those from before
	}
	return u.dev.PassUsers(u.running)
}

func (u *Users) follow(routes *routeTable, log *slog.Logger) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.routes = routes
	_ = routes.SetUsers(context.Background(), u.running) // kept for the first Enforce
	if len(u.running) > 0 {
		if err := u.letOut(); err != nil {
			log.Warn("letting the transports' programs around the tunnel failed; their next renewal tries again", "err", err)
		}
	}
}
