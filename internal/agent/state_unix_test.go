//go:build unix

package agent

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// Every place follows the same rules, on the way there too: a file or directory
// others can write, one that is someone else's, a symlink, a FIFO, and a file or a
// directory of secrets others can read are each refused, naming the path.
func TestEveryPlaceIsChecked(t *testing.T) {
	config := func(c Config) string { return c.ConfigPath }
	data := func(c Config) string { return c.DataDir }
	space := func(c Config) string { return filepath.Join(c.DataDir, SpaceDir) }
	preferences := func(c Config) string { return filepath.Join(c.DataDir, folder.PreferencesFile) }
	blobs := func(c Config) string { return c.blobDir() }
	inSpace := func(name string) func(Config) string {
		return func(c Config) string { return filepath.Join(space(c), name) }
	}
	above := func(place func(Config) string) func(Config) string {
		return func(c Config) string { return filepath.Dir(place(c)) }
	}
	files := map[string]func(Config) string{
		"config.json": config, "node.key": inSpace(NodeKeyFile), "space.pub": inSpace(TrustFile), "map.bin": Config.MapPath, "preferences.pb": preferences, "the space's preferences.pb": inSpace(folder.PreferencesFile),
	}
	private := map[string]func(Config) string{"space": space, "the cache's blobs": blobs}
	dirs := map[string]func(Config) string{
		"space": space, "the cache's blobs": blobs, "the data directory": data, "config.json's directory": above(config),
		"above the data directory": above(data), "the cache": above(blobs),
	}
	refused := func(name string, place func(Config) string, root bool, do func(t *testing.T, path string)) {
		t.Run(name, func(t *testing.T) {
			if root && os.Geteuid() != 0 {
				t.Skip("needs root to give a file away (runs in the lab)")
			}
			s := newTestSpace(t)
			c := located(withConfig(t, s.nodeDir(t, s.b, 1), deviceSample))
			choose(t, c, domain.Choices{KillSwitch: new(true), Exit: new("exit2")})
			if err := os.MkdirAll(c.blobDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			load := func() error {
				c := c
				if err := ApplySettings(&c, configFlags(t)); err != nil {
					return err
				}
				_, err := LoadState(c)
				return err
			}
			if err := load(); err != nil {
				t.Fatalf("as laid out: %v", err)
			}
			path := place(c)
			do(t, path)
			done := make(chan error, 1)
			go func() { done <- load() }()
			select {
			case err := <-done:
				if !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), path) {
					t.Fatalf("got %v, want a ConfigError naming %s", err, path)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("it hangs")
			}
		})
	}
	mode := func(perm os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, path string) { chmod(t, path, perm) }
	}
	for name, place := range files {
		refused(name+" readable by the group", place, false, mode(0o640))
		refused(name+" readable by all", place, false, mode(0o604))
		refused(name+" writable by others", place, false, mode(0o622))
		refused(name+" symlinked", place, false, moveAndLink)
		refused(name+" a FIFO", place, false, fifo)
		refused(name+" another user's", place, true, chown)
	}
	for name, place := range private {
		refused(name+" readable by others", place, false, mode(0o750))
	}
	for name, place := range dirs {
		refused(name+" writable by others", place, false, mode(0o770))
		refused(name+" symlinked", place, false, moveAndLink)
		refused(name+" another user's", place, true, chown)
	}
	refused("the data directory sticky and writable by all", data, false, mode(os.ModeSticky|0o777))
}

func TestAServersSeedsAreChecked(t *testing.T) {
	s := newTestSpace(t)
	c := serverConfig(s.nodeDir(t, s.a, 1))
	if err := os.Mkdir(c.folder().Seeds(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(c, Logs{}, testPlatform()); err != nil {
		t.Fatal(err)
	}
	chmod(t, c.folder().Seeds(), 0o750)
	if _, err := Prepare(c, Logs{}, testPlatform()); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), c.folder().Seeds()) {
		t.Errorf("others can read the seeds: %v", err)
	}
}

// A map elsewhere, and its directory, are checked as the default one is.
func TestAMapElsewhereIsChecked(t *testing.T) {
	s := newTestSpace(t)
	c := located(s.nodeDir(t, s.b, 1))
	other := filepath.Join(trusteddirtest.TempDir(t), "maps")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	c.MapFile = filepath.Join(other, "m.bin")
	writeFile(t, c.MapFile, s.build(t, 2), 0o600)
	st, err := LoadState(c)
	if err != nil {
		t.Fatal(err)
	}
	if st.Map.Header().Version != 2 || !st.OwnMapUnused {
		t.Fatalf("version %d, own map unused %v", st.Map.Header().Version, st.OwnMapUnused)
	}
	for _, path := range []string{c.MapFile, other} {
		chmod(t, path, 0o777)
		if _, err := LoadState(c); !errors.As(err, new(*ConfigError)) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s writable by others: %v", path, err)
		}
		chmod(t, path, 0o700)
	}
}

// A sticky ancestor others can write (like /tmp) is passed through: its
// entries can't be swapped by others, and a foreign one fails the owner
// check.
func TestLoadStatePassesThroughStickyAncestors(t *testing.T) {
	s := newTestSpace(t)
	c := located(s.nodeDir(t, s.b, 1))
	chmod(t, filepath.Dir(c.DataDir), os.ModeSticky|0o777)
	c.DataDir += "/"
	if _, err := LoadState(c); err != nil {
		t.Fatal(err)
	}
}

// A FIFO put where the map was never blocks the watcher, so it never
// blocks shutdown either.
func TestTheWatcherNeverBlocksOnAFIFO(t *testing.T) {
	dir := trusteddirtest.TempDir(t)
	path := filepath.Join(dir, MapFileName)
	fifo(t, path)
	reload := make(chan os.Signal)
	w := &mapWatcher{file: folder.Folder{Map: path}.MapFile(), interval: time.Hour, reload: reload, log: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	out := make(chan []byte, 1)
	go func() { done <- w.run(ctx, out) }()
	// The second is taken once the first's read is over.
	for range 2 {
		select {
		case reload <- syscall.SIGHUP:
		case <-time.After(5 * time.Second): // real: what hangs in a syscall stops a bubble's clock
			t.Fatal("the watcher blocks on a FIFO")
		}
	}
	cancel()
	<-done
	select {
	case b := <-out:
		t.Fatalf("delivered %q from a FIFO", b)
	default:
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// moveAndLink moves path aside and puts a symlink to it in its place.
func moveAndLink(t *testing.T, path string) {
	t.Helper()
	aside := path + ".real"
	if err := os.Rename(path, aside); err != nil {
		t.Fatal(err)
	}
	symlink(t, aside, path)
}

func fifo(t *testing.T, path string) {
	t.Helper()
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func chown(t *testing.T, path string) {
	t.Helper()
	if err := os.Chown(path, 4321, 4321); err != nil {
		t.Fatal(err)
	}
}

func chmod(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}
