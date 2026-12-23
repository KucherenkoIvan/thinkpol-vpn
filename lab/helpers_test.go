//go:build lab

package lab_test

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/lab"
)

// wgTimerScale is the factor the lab's thinkpol runs WireGuard's timers
// sped up by (lab.WGTimerScale). A bad setting fails the lab's build with
// its reason.
var wgTimerScale = func() int {
	n, err := lab.WGTimerScale()
	if err != nil {
		return lab.DefaultWGTimerScale
	}
	return n
}()

// waitListeners waits for n TCP listeners on port in node.
func waitListeners(t *testing.T, node *lab.Node, port, n int) {
	t.Helper()
	lab.Eventually(t, 30*time.Second, func() error {
		out, err := execRead(node, pollTimeout, "ss", "-H", "-lnt", fmt.Sprintf("sport = :%d", port))
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(out); got == "" || len(strings.Split(got, "\n")) < n {
			return fmt.Errorf("listeners on %d: %q", port, out)
		}
		return nil
	})
}

// ncFamily is nc's flag for a's family.
func ncFamily(a netip.Addr) string {
	if a.Is6() {
		return "-6"
	}
	return "-4"
}

// pingReceived reads how many pings were sent and how many came back from
// iputils ping's summary line.
func pingReceived(out string) (sent, received int, err error) {
	m := pingSummary.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, fmt.Errorf("no ping summary in %q", out)
	}
	sent, _ = strconv.Atoi(m[1])
	received, _ = strconv.Atoi(m[2])
	return sent, received, nil
}

var pingSummary = regexp.MustCompile(`(?m)^(\d+) packets transmitted, (\d+) (?:packets )?received`)
