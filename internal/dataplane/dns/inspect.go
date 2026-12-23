package dns

// HostReport is for diagnostics (`thinkpol diag`).
type HostReport struct {
	// Unreadable says why no source was read.
	Unreadable string
	Sources    []HostSource
}

// Name is "resolv.conf" or "systemd-resolved" on Linux, "scutil --dns" on
// macOS; on Windows "name rules" (NRPT), "Group Policy name rules" or "network
// adapters".
type HostSource struct {
	Name string
	// Unreadable says why the source couldn't be read.
	Unreadable string
	// Present: the source is there (systemd-resolved runs).
	Present   bool
	Resolvers []HostResolver
}

type HostResolver struct {
	// Interface is "" for a global one.
	Interface string
	// Scoped: scutil lists it for queries scoped to Interface only.
	Scoped  bool
	Servers []string
	// systemd-resolved's have "~" before a routing-only one; "~." takes every
	// name.
	Domains []string
	Search  []string
	// Order, Flags and Reach are scutil's; Options resolv.conf's or
	// scutil's.
	Order   int
	Flags   string
	Reach   string
	Options []string
	// NodeWritten: the node's own rewrite of resolv.conf.
	NodeWritten bool
}

func resolvConfReport(content []byte) HostResolver {
	r := HostResolver{NodeWritten: parseResolvConf(content).managed}
	for _, a := range nameservers(content) {
		r.Servers = append(r.Servers, a.String())
	}
	for _, f := range directives(content) {
		switch f[0] {
		case "search", "domain":
			r.Search = append(r.Search, f[1:]...)
		case "options":
			r.Options = append(r.Options, f[1:]...)
		}
	}
	return r
}
