package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

const mapPoll = 5 * time.Second

// mapWatcher watches the map file: the map is all a node takes; it never asks a
// controller (docs/design/security.md "Rules", rule 2). The file is the only way
// in: a map a peer handed over is saved there too.
type mapWatcher struct {
	path     string
	interval time.Duration
	reload   <-chan os.Signal
	log      *slog.Logger
	last     os.FileInfo

	keys NodeKeys
	// fileMu: Windows doesn't replace a file being read.
	fileMu sync.Mutex
	// newest is what save checks against: the map the node started with, or a
	// newer one that was in the file at the latest save.
	newest *netmap.Map
}

// errForeignMap is a map the space didn't sign, or no map.
var errForeignMap = errors.New("not a map of this space")

// save replaces the file with a map a peer handed over, for run to find as one
// copied there. It trusts nobody's word for what the envelope is: a server's worker
// hands it over.
func (w *mapWatcher) save(envelope []byte) error {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	if file, _, err := readMap(w.path); err == nil {
		if m, err := w.newest.Next(file); err == nil {
			w.newest = m
		}
	}
	m, err := w.newest.Next(envelope)
	if errors.Is(err, netmap.ErrNotNewer) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errForeignMap, err)
	}
	// One without this node is saved: the node follows its removal.
	if _, err := openSection(m, w.keys); err != nil && !errors.Is(err, netmap.ErrNotRecipient) {
		return err
	}
	d, err := openTrustedDir(filepath.Dir(w.path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.write(filepath.Base(w.path), envelope); err != nil {
		return err
	}
	w.log.Info("saved a newer map from a peer", "version", m.Header().Version, "map", w.path)
	return nil
}

func (w *mapWatcher) read() ([]byte, os.FileInfo, error) {
	w.fileMu.Lock()
	defer w.fileMu.Unlock()
	return readMap(w.path)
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
		envelope, fi, err := w.read()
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
