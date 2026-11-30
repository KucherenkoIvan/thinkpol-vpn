package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sysTree is a /proc/sys stand-in holding kv; readOnly makes its files
// unwritable, as a container's read-only /proc/sys.
func sysTree(t *testing.T, kv map[string]string, readOnly bool) procSysFS {
	t.Helper()
	root := t.TempDir()
	for k, v := range kv {
		p := filepath.Join(root, k)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if readOnly {
			mode = 0o444
		}
		if err := os.WriteFile(p, []byte(v+"\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	if os.Geteuid() == 0 && readOnly {
		t.Skip("root writes a file of mode 0444")
	}
	return procSysFS{root: root}
}

func TestEnsureSysctl(t *testing.T) {
	const key = "net/ipv4/ip_forward"
	is1 := func(v string) bool { return v == "1" }
	t.Run("already right on a read-only /proc/sys", func(t *testing.T) {
		sys := sysTree(t, map[string]string{key: "1"}, true)
		if err := ensureSysctl(sys, key, "1", "", is1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("written where it can be", func(t *testing.T) {
		sys := sysTree(t, map[string]string{key: "0"}, false)
		if err := ensureSysctl(sys, key, "1", "", is1); err != nil {
			t.Fatal(err)
		}
		if v, _ := sys.Read(key); v != "1" {
			t.Fatalf("reads %q after", v)
		}
	})
	t.Run("wrong on a read-only /proc/sys", func(t *testing.T) {
		sys := sysTree(t, map[string]string{key: "0"}, true)
		err := ensureSysctl(sys, key, "1", "", is1)
		var se *sysctlError
		if !errors.As(err, &se) {
			t.Fatalf("got %v, want a sysctlError", err)
		}
		for _, want := range []string{"net.ipv4.ip_forward is 0, needs 1", "docker run --sysctl net.ipv4.ip_forward=1"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q doesn't say %q", err, want)
			}
		}
	})
	t.Run("the hint names the default", func(t *testing.T) {
		link := "net/ipv6/conf/tp-space0/accept_ra"
		sys := sysTree(t, map[string]string{link: "1"}, true)
		err := ensureSysctl(sys, link, "0", "net/ipv6/conf/default/accept_ra", func(v string) bool { return v == "0" })
		if err == nil || !strings.Contains(err.Error(), "net.ipv6.conf.tp-space0.accept_ra is 1") ||
			!strings.Contains(err.Error(), "--sysctl net.ipv6.conf.default.accept_ra=0") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestContainerSysctls(t *testing.T) {
	rp := func(all, def string) map[string]string {
		return map[string]string{"net/ipv4/conf/all/rp_filter": all, "net/ipv4/conf/default/rp_filter": def}
	}
	for _, tc := range []struct {
		name    string
		kv      map[string]string
		egress  [2]bool
		refused []string // the sysctls the error names; none: no error
	}{
		{name: "no reverse-path filtering", kv: rp("0", "0")},
		{name: "loose", kv: rp("2", "2")},
		{name: "strict", kv: rp("1", "1"), refused: []string{"net.ipv4.conf.all.rp_filter", "net.ipv4.conf.default.rp_filter"}},
		{name: "strict by default", kv: rp("0", "1"), refused: []string{"net.ipv4.conf.default.rp_filter"}},
		{
			name: "no egress, no forwarding needed",
			kv:   merge(rp("0", "0"), map[string]string{"net/ipv4/ip_forward": "0", "net/ipv6/conf/all/forwarding": "0"}),
		},
		{
			name:   "egress in IPv4 only",
			kv:     merge(rp("0", "0"), map[string]string{"net/ipv4/ip_forward": "1", "net/ipv6/conf/all/forwarding": "0"}),
			egress: [2]bool{true, false},
		},
		{
			name:    "egress in IPv6 without its forwarding",
			kv:      merge(rp("0", "0"), map[string]string{"net/ipv4/ip_forward": "1", "net/ipv6/conf/all/forwarding": "0"}),
			egress:  [2]bool{true, true},
			refused: []string{"--sysctl net.ipv6.conf.all.forwarding=1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := sysTree(t, tc.kv, true)
			err := errors.Join(containerBaseline(sys), containerForwarding(sys, tc.egress))
			if len(tc.refused) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatalf("no error, want one naming %v", tc.refused)
			}
			for _, r := range tc.refused {
				if !strings.Contains(err.Error(), r) {
					t.Errorf("%q doesn't name %s", err, r)
				}
			}
		})
	}
}

func merge(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
