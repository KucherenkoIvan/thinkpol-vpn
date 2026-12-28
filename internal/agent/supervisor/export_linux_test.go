//go:build linux && !android

package supervisor

var SetNetSysctls = setNetSysctls

// WithUnboundAccepts turns on the negative control of the forged-ICMP tests
// (Options.unboundAccepts): the accepts take any established or related
// flow, whoever owns it. Test-only: production never sets it.
func WithUnboundAccepts(opts Options) Options {
	opts.unboundAccepts = true
	return opts
}

// WithArpOnOutput turns on the negative control of the forged-ARP test
// (Options.arpOnOutput): the arp chain sits on the ARP output hook, where
// a space's ARP never matches. Test-only: production never sets it.
func WithArpOnOutput(opts Options) Options {
	opts.arpOnOutput = true
	return opts
}

// GatePID is the running gate's, 0 for none.
func (s *Supervisor) GatePID() int {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if s.gate.conn == nil {
		return 0
	}
	return s.gate.proc.pid
}

// ContainerSysctls are a test's container sysctls (WithContainerSysctls).
type ContainerSysctls struct{ c *containerSys }

// Set changes a sysctl under the server, as only something outside the
// container could.
func (s ContainerSysctls) Set(key, value string) { s.c.set(key, value) }

// Written lists every write the server made to them.
func (s ContainerSysctls) Written() []string { return s.c.written() }

// WithContainerSysctls gives opts a container's network sysctls: a
// read-only /proc/sys/net holding what the runbook's run line sets, over
// the real ones for any other key. Test-only: the lab's nodes have a
// writable one, where container mode refuses to start.
func WithContainerSysctls(opts Options) (Options, ContainerSysctls) {
	c := newContainerSys(runLineSysctls)
	c.base = procSysFS{root: "/proc/sys"}
	opts.sysctls = c
	return opts, ContainerSysctls{c}
}
