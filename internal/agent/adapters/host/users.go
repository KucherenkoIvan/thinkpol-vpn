package host

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
)

// Users lets the users that the transports' programs run as go around the tunnel, through the
// firewall and by the route table, while there is one, and confines the user that listens for
// strangers to the little it may do.
type Users struct {
	dev *Device
	// around is whether there is a tunnel to go around: not while the overlay
	// alone is routed.
	around func() bool

	mu       sync.Mutex
	running  []uint32
	confined *firewall.Confined
	routes   *routeTable
	tun      string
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
	u.route(ctx, log)
	return u.letOut()
}

// Confine has user send no more than r says, and around the tunnel, or with a nil r
// forgets it. The caller has no process of that user before the first or after the last. Any
// goroutine may call it.
func (u *Users) Confine(user uint32, r *firewall.Reach, log *slog.Logger) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.confined = nil
	if r != nil {
		u.confined = &firewall.Confined{User: user, Reach: *r}
	}
	u.route(context.Background(), log)
	return u.pass()
}

func (u *Users) route(ctx context.Context, log *slog.Logger) {
	if u.routes == nil {
		return
	}
	if err := u.routes.SetUsers(context.WithoutCancel(ctx), u.routed()); err != nil {
		log.Warn("the route table takes a user of a transport's later", "err", err) // it keeps trying
	}
}

func (u *Users) routed() []uint32 {
	if u.confined == nil {
		return u.running
	}
	users := append(slices.Clone(u.running), u.confined.User)
	slices.Sort(users)
	return users
}

func (u *Users) letOut() error {
	if !u.around() && u.confined == nil {
		return nil // the firewall forgets those from before
	}
	return u.pass()
}

func (u *Users) pass() error {
	around := u.around()
	if u.confined != nil {
		u.confined.TUN, u.confined.AroundTunnel = u.tun, around
	}
	if !around {
		return u.dev.PassUsers(nil, u.confined)
	}
	return u.dev.PassUsers(u.running, u.confined)
}

func (u *Users) follow(routes *routeTable, tun string, log *slog.Logger) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.routes, u.tun = routes, tun
	_ = routes.SetUsers(context.Background(), u.routed()) // kept for the first Enforce
	if len(u.running) > 0 {
		if err := u.letOut(); err != nil {
			log.Warn("letting the transports' programs around the tunnel failed; their next renewal tries again", "err", err)
		}
	}
}
