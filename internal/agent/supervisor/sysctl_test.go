package supervisor

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// containerSys is a container's network sysctls as container mode sees
// them: kv, then base for any other key (nil: none there), on a read-only
// mount unless writable. Every write is recorded, and refused unless
// writable.
type containerSys struct {
	base     netSysctls
	writable bool

	mu     sync.Mutex
	kv     map[string]string
	modes  map[string]fs.FileMode
	writes []string
}

func newContainerSys(kv map[string]string) *containerSys {
	return &containerSys{kv: maps.Clone(kv)}
}

func (c *containerSys) Read(key string) (string, error) {
	c.mu.Lock()
	v, ok := c.kv[key]
	c.mu.Unlock()
	switch {
	case ok:
		return v, nil
	case c.base != nil:
		return c.base.Read(key)
	}
	return "", fmt.Errorf("sysctl %s: %w", key, fs.ErrNotExist)
}

func (c *containerSys) Write(key, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, key+"="+value)
	if !c.writable {
		return fmt.Errorf("sysctl %s: read-only file system", key)
	}
	c.kv[key] = value
	return nil
}

func (c *containerSys) Mode(key string) (fs.FileMode, error) {
	c.mu.Lock()
	m, ok := c.modes[key]
	c.mu.Unlock()
	switch {
	case ok:
		return m, nil
	case c.base != nil:
		return c.base.Mode(key)
	}
	return 0, fmt.Errorf("sysctl %s: %w", key, fs.ErrNotExist)
}

func (c *containerSys) Glob(string) ([]string, error) { return nil, nil }

func (c *containerSys) ReadOnly() (bool, error) { return !c.writable, nil }

// set changes a sysctl under the server, as only something outside the
// container could.
func (c *containerSys) set(key, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kv[key] = value
}

func (c *containerSys) written() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.writes)
}

// runLineSysctls are what the runbook's run line sets: every sysctl
// container mode checks, as it needs it.
var runLineSysctls = map[string]string{
	"net/ipv4/conf/all/rp_filter":         "2",
	"net/ipv4/conf/default/rp_filter":     "2",
	"net/ipv4/ip_forward":                 "1",
	"net/ipv6/conf/all/forwarding":        "1",
	"net/ipv4/ip_unprivileged_port_start": "0",
}

// TestASysctlIsWrittenOrNamedWithItsDockerFlag: in namespaces mode a
// sysctl already right is left alone, a wrong one written where it can
// be, and one that can't be is an error naming the docker run --sysctl
// that sets it (the default's, for an interface not there yet).
func TestASysctlIsWrittenOrNamedWithItsDockerFlag(t *testing.T) {
	const forward = "net/ipv4/ip_forward"
	const link = "net/ipv6/conf/tp-space0/accept_ra"
	for _, tc := range []struct {
		name       string
		key, has   string
		readOnly   bool
		want, hint string
		after      string   // the value after, when it is right
		errorSays  []string // none: no error
	}{
		{name: "already right on a read-only /proc/sys", key: forward, has: "1", readOnly: true, want: "1", after: "1"},
		{name: "written where it can be", key: forward, has: "0", want: "1", after: "1"},
		{name: "wrong on a read-only /proc/sys", key: forward, has: "0", readOnly: true, want: "1",
			errorSays: []string{"net.ipv4.ip_forward is 0, needs 1", "docker run --sysctl net.ipv4.ip_forward=1"}},
		{name: "the hint names the default", key: link, has: "1", readOnly: true, want: "0", hint: "net/ipv6/conf/default/accept_ra",
			errorSays: []string{"net.ipv6.conf.tp-space0.accept_ra is 1", "--sysctl net.ipv6.conf.default.accept_ra=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := sysTree(t, map[string]string{tc.key: tc.has}, tc.readOnly)
			ok := func(v string) bool { return v == tc.want }
			err := ensureSysctl(sys, tc.key, tc.want, tc.hint, ok)
			if len(tc.errorSays) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				if v, _ := sys.Read(tc.key); v != tc.after {
					t.Fatalf("reads %q after, want %q", v, tc.after)
				}
				return
			}
			if se := (*sysctlError)(nil); !errors.As(err, &se) {
				t.Fatalf("got %v, want a sysctlError", err)
			}
			for _, want := range tc.errorSays {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q doesn't say %q", err, want)
				}
			}
		})
	}
}

// TestContainerModeChecksItsSysctlsAndWritesNone: container mode needs
// every sysctl it could ever need at its start, whatever the map (loose
// reverse-path filtering, forwarding in both families, low ports bindable
// without NET_BIND_SERVICE), names the --sysctl of each one that is wrong,
// and writes none of them, not even where it could.
func TestContainerModeChecksItsSysctlsAndWritesNone(t *testing.T) {
	with := func(kv map[string]string) map[string]string {
		out := maps.Clone(runLineSysctls)
		maps.Copy(out, kv)
		for k, v := range kv {
			if v == "" {
				delete(out, k)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name           string
		kv             map[string]string
		netBindService bool
		refused        []string // the --sysctl flags the error names; none: no error
	}{
		{name: "the run line", kv: runLineSysctls},
		{name: "no reverse-path filtering", kv: with(map[string]string{"net/ipv4/conf/all/rp_filter": "0", "net/ipv4/conf/default/rp_filter": "0"})},
		{name: "strict reverse-path filtering", kv: with(map[string]string{"net/ipv4/conf/all/rp_filter": "1", "net/ipv4/conf/default/rp_filter": "1"}),
			refused: []string{"--sysctl net.ipv4.conf.all.rp_filter=2", "--sysctl net.ipv4.conf.default.rp_filter=2"}},
		{name: "strict by default", kv: with(map[string]string{"net/ipv4/conf/default/rp_filter": "1"}),
			refused: []string{"--sysctl net.ipv4.conf.default.rp_filter=2"}},
		{name: "no IPv4 forwarding, whatever the map", kv: with(map[string]string{"net/ipv4/ip_forward": "0"}),
			refused: []string{"net.ipv4.ip_forward is 0, needs 1", "--sysctl net.ipv4.ip_forward=1"}},
		{name: "no IPv6 forwarding", kv: with(map[string]string{"net/ipv6/conf/all/forwarding": "0"}),
			refused: []string{"--sysctl net.ipv6.conf.all.forwarding=1"}},
		{name: "a kernel without IPv6", kv: with(map[string]string{"net/ipv6/conf/all/forwarding": ""})},
		{name: "no IPv4 forwarding switch at all", kv: with(map[string]string{"net/ipv4/ip_forward": ""}),
			refused: []string{"net.ipv4.ip_forward is unreadable", "--sysctl net.ipv4.ip_forward=1"}},
		{name: "low ports need NET_BIND_SERVICE", kv: with(map[string]string{"net/ipv4/ip_unprivileged_port_start": "1024"}),
			refused: []string{"--sysctl net.ipv4.ip_unprivileged_port_start=0", "NET_BIND_SERVICE"}},
		{name: "low ports with NET_BIND_SERVICE", kv: with(map[string]string{"net/ipv4/ip_unprivileged_port_start": "1024"}), netBindService: true},
	} {
		for _, writable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, writable %v", tc.name, writable), func(t *testing.T) {
				sys := newContainerSys(tc.kv)
				sys.writable = writable
				err := checkContainerSysctls(sys, tc.netBindService)
				if w := sys.written(); len(w) != 0 {
					t.Errorf("container mode wrote %v", w)
				}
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
}

// TestContainerForwardingIsCheckedPerFamily: past the start, a map's
// egress is checked against the forwarding the container has, per family
// it uses, and nothing is written.
func TestContainerForwardingIsCheckedPerFamily(t *testing.T) {
	sys := newContainerSys(map[string]string{"net/ipv4/ip_forward": "1", "net/ipv6/conf/all/forwarding": "0"})
	sys.writable = true
	if err := checkContainerForwarding(sys, [2]bool{true, false}); err != nil {
		t.Fatalf("IPv4 egress, IPv4 forwarded: %v", err)
	}
	err := checkContainerForwarding(sys, [2]bool{true, true})
	if err == nil || !strings.Contains(err.Error(), "--sysctl net.ipv6.conf.all.forwarding=1") {
		t.Fatalf("IPv6 egress, IPv6 not forwarded: %v", err)
	}
	if w := sys.written(); len(w) != 0 {
		t.Errorf("wrote %v", w)
	}
}

// TestContainerModeRefusesAHost: container mode runs only where
// /proc/sys/net is read-only and the network namespace isn't the host's.
func TestContainerModeRefusesAHost(t *testing.T) {
	for _, tc := range []struct {
		name          string
		writable      bool
		initNet       bool
		conntrackMode fs.FileMode
		says          string // empty: allowed
	}{
		{name: "a container", says: ""},
		{name: "a host, or a privileged container", writable: true, says: "/proc/sys/net is writable"},
		{name: "a host's network namespace (--network host)", initNet: true, says: "--network host"},
		{name: "a host's network namespace, told by conntrack's limit", conntrackMode: 0o644, says: "--network host"},
		{name: "a container's conntrack limit", conntrackMode: 0o444},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sys := newContainerSys(runLineSysctls)
			sys.writable = tc.writable
			if tc.initNet {
				sys.set(initNetnsOnly, "1000")
			}
			if tc.conntrackMode != 0 {
				sys.modes = map[string]fs.FileMode{initNetnsWritable: tc.conntrackMode}
			}
			err := checkConfined(sys)
			if tc.says == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("got %v, want a refusal saying %q", err, tc.says)
			}
		})
	}
}
