package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const mapPoll = 5 * time.Second

// mapWatcher watches the map file: the map is all a node takes; it never asks a
// admin app (docs/design/security.md "Rules", rule 2). The file is the only way
// in: a map a peer handed over is saved there too.
type mapWatcher struct {
	interval time.Duration
	reload   <-chan os.Signal
	log      *slog.Logger
	keys     NodeKeys

	saved  chan struct{} // signalled once take has written the file
	fileMu sync.Mutex
	file   mapFile
	// newest is what save checks against: the map the node started with, or a
	// newer one that was in the file at the latest save.
	newest *netmap.Map
}

// errForeignMap is a map the space didn't sign, or no map.
var errForeignMap = fmt.Errorf("%w: not a map of this space", domain.ErrMapRefused)

// take replaces the file with a map a peer or a local caller handed over, for run
// to find as one copied there. It trusts nobody's word for what the envelope is: a
// server's worker hands it over. The newest map itself is no error.
// It returns the map.
func (w *mapWatcher) take(envelope []byte) (*netmap.Map, error) {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	newest := w.newestLocked()
	if bytes.Equal(envelope, newest.Bytes()) {
		return newest, nil
	}
	m, _, err := domain.NextMap(newest, envelope, w.keys.Map, w.keys.ID)
	switch {
	case errors.Is(err, domain.ErrMapNotNewer):
		return nil, err
	case m == nil:
		return nil, fmt.Errorf("%w: %w", errForeignMap, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", domain.ErrMapRefused, err)
	}
	if err := w.file.Write(envelope); err != nil {
		return nil, err
	}
	select {
	case w.saved <- struct{}{}:
	default:
	}
	w.log.Info("saved a newer map", "version", m.Header().Version, "map", w.file.Path())
	return m, nil
}

func (w *mapWatcher) save(envelope []byte) error {
	_, err := w.take(envelope)
	return err
}

func (w *mapWatcher) newestLocked() *netmap.Map {
	if file, err := w.file.Read(); err == nil {
		if m, err := w.newest.Next(file); err == nil {
			w.newest = m
		}
	}
	return w.newest
}

// current is the newest map, which the node may not run yet.
func (w *mapWatcher) current() *netmap.Map {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	return w.newestLocked()
}

func (w *mapWatcher) changed(forced bool) ([]byte, error) {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	return w.file.Changed(forced)
}

// run leaves it to the receiver whether the file is a newer map.
func (w *mapWatcher) run(ctx context.Context, out chan []byte) error {
	tick := time.NewTicker(w.interval)
	defer tick.Stop()
	var lastErr string
	for {
		forced := false
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-w.saved:
		case <-w.reload:
			forced = true
			w.log.Info("reload requested", "map", w.file.Path())
		}
		envelope, err := w.changed(forced)
		if err != nil {
			// Said once until it changes: a refused file stays refused on every
			// poll. One being replaced by hand can be missing for a moment.
			if err.Error() != lastErr {
				w.log.Warn("reading the map file", "err", err)
				lastErr = err.Error()
			}
			continue
		}
		if envelope == nil {
			continue
		}
		lastErr = ""
		select {
		case <-out:
		default:
		}
		out <- envelope
	}
}
