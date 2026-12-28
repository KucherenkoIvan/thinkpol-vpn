//go:build linux && !android

package worker_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Run needs the supervisor's socket at ipc.ControlFD; started
// by hand (no such socket) it fails before touching anything. Workers
// themselves are tested through the supervisor, which sets up the namespaces.
// It takes that descriptor over, so it gets a process of its own: here it may
// be another test's.
func TestRefusesWithoutItsSocket(t *testing.T) {
	if os.Getenv("WORKER_BY_HAND") != "" {
		fmt.Println(worker.Run(context.Background(), netmap.NewSpaceID(), worker.Idle))
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRefusesWithoutItsSocket$")
	cmd.Env = append(os.Environ(), "WORKER_BY_HAND=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "socket") {
		t.Fatalf("Run without the supervisor's sockets: %v\n%s", err, out)
	}
}
