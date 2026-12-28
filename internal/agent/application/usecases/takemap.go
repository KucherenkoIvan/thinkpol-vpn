package usecases

import (
	"errors"
	"log/slog"
	"sync"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// MapCommands is any node taking its space's maps.
type MapCommands struct {
	SettingsQuery
	Member *domain.Membership
	Conn   *domain.Connection
	Report ports.Report
	Log    *slog.Logger

	// choosing keeps what is checked, stored and shown of the choices in one order.
	choosing sync.Mutex
}

// TakeDefaults takes the space's from the map there is: once before the first Settings, for
// Take does it itself.
func (c *MapCommands) TakeDefaults() {
	c.choosing.Lock()
	defer c.choosing.Unlock()
	c.space.Store(new(domain.SpaceChoices(c.Member.Section())))
	c.showChosen()
}

func (c *MapCommands) showChosen() domain.Settings {
	s := c.Settings()
	c.Report.Chose(c.member(), s)
	return s
}

// Take is false if the node keeps the map it has. A map refused is counted, one merely not
// newer isn't.
func (c *MapCommands) Take(envelope []byte) (step domain.Step, taken bool) {
	err := c.Member.TakeMap(envelope)
	version := c.Member.Map().Header().Version
	switch {
	case errors.Is(err, netmap.ErrNotNewer):
		c.Log.Debug("map not newer, ignored", "version", version)
		return domain.Stay, false
	case err != nil:
		c.Log.Warn("map refused, keeping the current one", "version", version, "err", err, "details", ddd.DomainErrorDetails(err))
		c.Report.MapRefused()
		return domain.Stay, false
	}
	c.TakeDefaults()
	step, err = c.Conn.MapTaken(c.Member.Out())
	c.refused(err)
	return step, true
}

// Served is a closed off node having tried to serve its map.
func (c *MapCommands) Served(serving bool) { c.refused(c.Conn.Served(serving)) }

func (c *MapCommands) refused(err error) {
	if err != nil {
		c.Log.Error("connection", "err", err, "details", ddd.DomainErrorDetails(err))
	}
}
