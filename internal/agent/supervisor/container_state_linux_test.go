//go:build linux && !android

package supervisor

import (
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

// TestContainerTableNamesTheWorkersUser: the container's table names the
// user its worker runs as (meta skuid), UIDBase before it runs, and
// refuses a worker running as any other user rather than leave its
// sockets out of the worker's rules.
func TestContainerTableNamesTheWorkersUser(t *testing.T) {
	const base = 2000300000
	s := &Supervisor{opts: Options{UIDBase: base}, workers: map[netmap.SpaceID]*worker{}}
	if st, err := s.containerState(); err != nil || st.uid != base {
		t.Fatalf("no worker: uid %d, %v; want %d", st.uid, err, base)
	}
	var space netmap.SpaceID
	s.workers[space] = &worker{uid: base}
	if st, err := s.containerState(); err != nil || st.uid != base {
		t.Fatalf("the worker as %d: uid %d, %v; want %d", base, st.uid, err, base)
	}
	s.workers[space] = &worker{uid: base + 1}
	if st, err := s.containerState(); err == nil || !strings.Contains(err.Error(), "uid 2000300001") {
		t.Fatalf("the worker as %d: uid %d, %v; want a refusal", base+1, st.uid, err)
	}
}
