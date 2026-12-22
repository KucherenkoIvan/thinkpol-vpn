package agent

import (
	"context"
	"log/slog"
	"os"
	"time"
)

const mapPoll = 5 * time.Second

// mapWatcher watches the map file: the map is all a node takes; it never asks a
// controller (docs/design/security.md "Rules", rule 2).
type mapWatcher struct {
	path     string
	interval time.Duration
	reload   <-chan os.Signal
	log      *slog.Logger
	last     os.FileInfo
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
		case <-w.reload:
			forced = true
			w.log.Info("reload requested", "map", w.path)
		}
		if !forced {
			changed, err := mapChanged(w.last, w.path)
			if err != nil {
				// A map being replaced by hand can be missing for a moment.
				if err.Error() != lastErr {
					w.log.Warn("checking the map file", "err", err)
					lastErr = err.Error()
				}
				continue
			}
			if !changed {
				continue
			}
		}
		envelope, fi, err := readMap(w.path)
		if err != nil {
			// Said once until it changes: a refused file stays refused
			// (and stays changed) on every poll.
			if err.Error() != lastErr {
				w.log.Warn("reading the map file", "err", err)
				lastErr = err.Error()
			}
			continue
		}
		lastErr = ""
		w.last = fi
		select {
		case <-out:
		default:
		}
		out <- envelope
	}
}
