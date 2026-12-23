package routetable

import "net/netip"

// GuardReport is the leak guard as the host holds it, whether or not a Guard
// runs. An Unreadable field says why its part couldn't be read.
type GuardReport struct {
	// Unreadable: why nothing of the guard could be read.
	Unreadable string
	// Where is like "nftables table inet thinkpol-guard", "pf anchor
	// com.apple/000.thinkpol" or a WFP sublayer.
	Where string
	// PresentUnknown: the anchor's rules were unreadable. The rest is empty
	// unless Present.
	Present, PresentUnknown bool
	Rules                   []GuardRuleReport
	RulesUnreadable         string
	// Exempt is what the guard lets out by destination, as the fewest
	// prefixes.
	Exempt           []netip.Prefix
	ExemptUnreadable string
	// NFTables is set on Linux.
	NFTables *NFTablesReport
	// PF is set on macOS.
	PF *PFReport
}

type GuardRuleReport struct {
	// Chain is the nftables chain (Linux) or the WFP layer (Windows) it is in.
	Chain string
	// Text is pfctl's line on macOS; on Linux the rule's expressions rendered
	// nft-like, raw payloads as `@nh,192,128`; on Windows a WFP filter,
	// another program's that may decide before the guard's too.
	Text string
	// Counted: the rule has counters; on Linux only those with a counter
	// expression do.
	Counted        bool
	Packets, Bytes uint64
	// Evaluations and States are pf's (macOS).
	Evaluations, States uint64
}

type NFTablesReport struct {
	// Dormant: the table's chains are unhooked, so it filters nothing.
	Dormant          bool
	ChainsUnreadable string
	Chains           []NFTChainReport
}

type NFTChainReport struct {
	Name string
	// Hook, Priority and Policy are a base chain's; empty for a regular one.
	Hook     string
	Priority int
	Policy   string
}

type PFReport struct {
	Enabled           bool
	EnabledUnreadable string
	// GuardCheck is "hooked", "bypassed" (a quick pass above the hook) or
	// "missing"; MainRules is its evidence, the main ruleset's lines up to the
	// hook.
	GuardCheck string
	MainRules  []string
	// Skipped is every name pf skips (`set skip on`); AnchorsBefore the
	// anchors under com.apple that sort before the guard's.
	Skipped, AnchorsBefore []string
	GuardCheckUnreadable   string
	// Reference is the `pfctl -E` reference the guard's record names.
	Reference           *PFReferenceReport
	ReferenceUnreadable string
}

// PFReferenceReport leaves out the token, which names the reference to `pfctl
// -X`: it stays in its owner's record.
type PFReferenceReport struct {
	// Recorded false: the record names no reference, and the rest is empty.
	Recorded bool
	// Stale: the record is of another boot session, and holds nothing now.
	Stale bool
	Pid   int
	// PidOnly: `pfctl -E` printed no readable token, and the lookup by pid
	// hasn't found it yet.
	PidOnly bool
	// Held: pf lists the token as taken by that pid.
	Held           bool
	HeldUnreadable string
}
