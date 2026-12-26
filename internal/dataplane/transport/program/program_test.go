package program_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

// badPrograms is testdata/bad under each name.
func badPrograms(t *testing.T, names ...string) map[string]string {
	t.Helper()
	built := buildFrom(t, "./testdata/bad", "bad")
	paths := map[string]string{}
	for _, name := range names {
		paths[name] = filepath.Join(filepath.Dir(built), name)
		if err := os.Link(built, paths[name]); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func TestProgramThatDoesNotServe(t *testing.T) {
	t.Parallel()
	want := map[string]program.Reason{
		"exits": program.NoStart, "talks": program.NoStart, "serves-tcp": program.NoStart, "other-version": program.NoStart,
		"freezes": program.NoAnswer,
	}
	paths := badPrograms(t, "exits", "talks", "serves-tcp", "other-version", "freezes")
	for name, reason := range want {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProgram(t, paths[name])
			err := p.Run(t.Context(), func(program.Dial) error { t.Error("it counted as running"); return nil })
			var ended *program.EndError
			if !errors.As(err, &ended) || ended.Reason != reason {
				t.Fatalf("ended with %v, want reason %s", err, reason)
			}
			if name == "exits" && !strings.Contains(err.Error(), "no such door") {
				t.Errorf("%q leaves out the program's last words", err)
			}
			if left, _ := os.ReadDir(p.Dir); len(left) > 0 {
				t.Errorf("left %v", left)
			}
		})
	}
}

// Its links end with it, dials say why until the next start, and then work.
func TestCrashedProgramIsStartedAgain(t *testing.T) {
	t.Parallel()
	p := newProgram(t, badPrograms(t, "crashes")["crashes"])
	tr := program.New("tested")
	ctx, cancel := context.WithCancel(t.Context())
	ups, downs, kept := make(chan struct{}, 8), make(chan error, 8), make(chan struct{})
	go func() {
		defer close(kept)
		p.Keep(ctx, func(dial program.Dial) error {
			c, err := dial()
			if err == nil {
				err = tr.Attach(ctx, c)
			}
			if err == nil {
				ups <- struct{}{}
			}
			return err
		}, func(why error) {
			tr.Detach(why)
			downs <- why
		})
	}()
	defer func() { cancel(); <-kept }()
	for range 2 {
		<-ups
		l, err := tr.Dial(ctx, "192.0.2.1:1", transport.DialConfig{Credential: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.WritePacket([]byte("now")); err != nil {
			t.Fatal(err)
		}
		if _, err := l.ReadPacket(make([]byte, transport.MaxPacketSize)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a link of a crashed program: %v, want net.ErrClosed", err)
		}
		var ended *program.EndError
		if why := <-downs; !errors.As(why, &ended) || ended.Reason != program.Exited {
			t.Fatalf("down because of %v, want reason %s", why, program.Exited)
		}
		if _, err := tr.Dial(ctx, "192.0.2.1:1", transport.DialConfig{}); !errors.As(err, &ended) {
			t.Fatalf("a dial between two starts: %v, want what ended the program", err)
		}
	}
}

// A flood stops at what core holds of a link nobody reads, and the program still answers.
func TestFloodIsHeldBack(t *testing.T) {
	t.Parallel()
	tr := run(t, badPrograms(t, "floods")["floods"])
	var links []transport.Link
	for range 4 {
		l, err := tr.Dial(t.Context(), "192.0.2.1:1", transport.DialConfig{Credential: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		links = append(links, l)
	}
	buf := make([]byte, transport.MaxPacketSize)
	for _, l := range links { // each link has its share while the ones before it stay unread
		for range 100 {
			if _, err := l.ReadPacket(buf); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, l := range links {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	}
}
