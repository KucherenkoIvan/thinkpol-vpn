package plugins

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
	"github.com/KucherenkoIvan/thinkpol-vpn/transportplugin"
)

var _ ports.PluginGateway = Installed{}

// testPlugin is this test binary where a trial starts it.
type testPlugin struct {
	pluginv1.UnimplementedTransportServiceServer
}

func (testPlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "pigeon", Version: "7"}, nil
}

func TestMain(m *testing.M) {
	if os.Getenv(transportplugin.Handshake.MagicCookieKey) != "" {
		transportplugin.Serve(testPlugin{})
		return
	}
	os.Exit(m.Run())
}

func file(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { // not executable, like a download
		t.Fatal(err)
	}
	return path
}

// has checks which programs are installed.
func (i Installed) has(t *testing.T, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(i.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() != pluginLock {
			names = append(names, e.Name())
		}
	}
	if !slices.Equal(names, want) {
		t.Errorf("programs %v, want %v", names, want)
	}
}

func TestWhatWasTriedIsInstalled(t *testing.T) {
	if err := program.Supported(); err != nil {
		t.Skip(err)
	}
	runs, err := os.MkdirTemp("", "tp") // t.TempDir's paths are too long for a socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runs) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	i := Installed{Dir: filepath.Join(trusteddirtest.TempDir(t), "data", "plugins"), RunDir: runs}
	hold := func() (release func()) {
		t.Helper()
		release, err := i.Hold()
		if err != nil {
			t.Fatal(err)
		}
		return release
	}

	release := hold()
	if _, err := i.Hold(); !errors.Is(err, trusteddir.ErrLocked) {
		t.Errorf("held twice: %v", err)
	}
	for name, content := range map[string]string{"not a plugin": "#!/bin/sh\necho no\n", "not a program": "text"} {
		if about, err := i.Try(t.Context(), file(t, content)); err == nil {
			t.Errorf("%s is taken as %+v", name, about)
		}
	}
	if _, err := i.Try(t.Context(), filepath.Dir(self)); err == nil {
		t.Error("a folder is taken")
	}
	script := "#!/bin/sh\nexec " + self + "\n"
	from := file(t, script)
	if about, err := i.Try(t.Context(), from); err != nil || about != (domain.Plugin{Name: "pigeon", Version: "7"}) {
		t.Fatalf("%+v, %v", about, err)
	}
	// Somebody changes the file once it was tried.
	if err := os.WriteFile(from, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := i.Install("pigeon"); err != nil {
		t.Fatal(err)
	}
	release()
	i.has(t, "pigeon")
	got, err := os.ReadFile(i.Path("pigeon"))
	fi, serr := os.Stat(i.Path("pigeon"))
	if err := errors.Join(err, serr); err != nil || string(got) != script || fi.Mode().Perm() != 0o755 {
		t.Errorf("installed %q, %v, %v", got, fi.Mode(), err)
	}

	release = hold()
	if _, err := i.Try(t.Context(), self); err != nil {
		t.Fatal(err)
	}
	release()
	i.has(t, "pigeon") // the tried one is dropped

	theirs := file(t, "installed by hand")
	if err := errors.Join(i.Remove(theirs), i.Remove(i.Path("pigeon")), i.Remove(i.Path("pigeon"))); err != nil {
		t.Error(err)
	}
	i.has(t)
	if _, err := os.Stat(theirs); err != nil {
		t.Error(err)
	}
}

// A run first ends what its user has.
func TestNoTwoProgramsShareAUser(t *testing.T) {
	programs := Programs(map[string]string{"raven": "/opt/raven", "pigeon": "/opt/pigeon"}, slog.New(slog.DiscardHandler))
	got := []uint32{TrialUID, programs["pigeon"].UID, programs["raven"].UID}
	want := Users(len(programs))
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(slices.Compact(got)) != 3 {
		t.Errorf("users %v, want %v", got, want)
	}
}
