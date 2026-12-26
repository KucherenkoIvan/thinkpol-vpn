//go:build linux && !android

package firewall

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStrictReversePathIsRefusedOnTheWayOut(t *testing.T) {
	for name, tc := range map[string]struct {
		all, out, tunnel string
		refused          bool
	}{
		"strict for all":        {"1", "0", "0", true},
		"strict on the way out": {"0", "1", "0", true},
		"loose for all":         {"2", "1", "1", false},
		"loose on the way out":  {"1", "2", "1", false},
		"off":                   {"0", "0", "0", false},
		"strict on the tunnel":  {"0", "0", "1", false},
	} {
		t.Run(name, func(t *testing.T) {
			proc := t.TempDir()
			write := func(path, text string) {
				path = filepath.Join(proc, path)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("net/route", "Iface\tDestination\tGateway\neth0\t00000000\t010200C0\ntun0\t00004064\t00000000")
			for where, value := range map[string]string{"all": tc.all, "eth0": tc.out, "tun0": tc.tunnel} {
				write("sys/net/ipv4/conf/"+where+"/rp_filter", value)
			}
			if err := checkReversePath(proc); (err != nil) != tc.refused {
				t.Errorf("%v, want refused %v", err, tc.refused)
			}
		})
	}
}
