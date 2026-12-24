package agent

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

func TestTheWatcherDeliversChangedMaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := trusteddirtest.TempDir(t)
		path := filepath.Join(dir, MapFileName)
		writeFile(t, path, []byte("version 1"), 0o600)
		_, fi, err := readMap(path)
		if err != nil {
			t.Fatal(err)
		}
		reload := make(chan os.Signal, 1)
		logs := logring.New(1 << 16)
		w := &mapWatcher{path: path, interval: 10 * time.Millisecond, reload: reload, log: slog.New(slog.NewTextHandler(logs, nil)), last: fi}
		out := make(chan []byte, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- w.run(ctx, out) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()

		select {
		case b := <-out:
			t.Fatalf("delivered %q though nothing changed", b)
		case <-time.After(10 * w.interval):
		}

		// Replaced the way `tpol-admin map build` writes it: a new file renamed over.
		tmp := filepath.Join(dir, "map.tmp")
		writeFile(t, tmp, []byte("version 2"), 0o600)
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		expect(t, out, "version 2")

		// Missing for a while, then back.
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		bubble.Pass(10 * w.interval)
		// Back whole: written in place, a poll could read it still empty.
		replace := func(data []byte, perm os.FileMode) {
			t.Helper()
			writeFile(t, tmp, data, perm)
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
		}
		replace([]byte("version 3!"), 0o600)
		expect(t, out, "version 3!")

		// A refused file (others may write it) is said once, not on every
		// poll; modes aren't checked on Windows.
		if runtime.GOOS != "windows" {
			replace([]byte("refused"), 0o666)
			bubble.Pass(10 * w.interval)
			if c := strings.Count(logs.String(), "reading the map file"); c != 1 {
				t.Fatalf("%d warnings:\n%s", c, logs.String())
			}
		}
		replace([]byte("version 4!"), 0o600)
		expect(t, out, "version 4!")

		// SIGHUP reads it even unchanged.
		reload <- os.Interrupt
		expect(t, out, "version 4!")
	})
}

func expect(t *testing.T, out <-chan []byte, want string) {
	t.Helper()
	select {
	case b := <-out:
		if !bytes.Equal(b, []byte(want)) {
			t.Fatalf("delivered %q, want %q", b, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%q not delivered", want)
	}
}
