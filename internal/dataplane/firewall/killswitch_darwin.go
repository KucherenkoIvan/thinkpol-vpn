package firewall

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// The anchor sorts after the guard's, which counts any anchor before its own
// as a bypass.
const (
	KillSwitchAnchor = "com.apple/001.thinkpol-killswitch"
	killSwitchTable  = "thinkpol_killswitch"
	killSwitchNoDNS  = "thinkpol_killswitch_nodns"
	killSwitchSites  = "thinkpol_sites"
	killSwitchRecord = "pf-killswitch.token"
	killSwitchHeader = "# thinkpol firewall: the pf enable reference (pfctl -E) the kill switch holds; released with pfctl -X"
)

const KillSwitchPlace = "the pf anchor " + KillSwitchAnchor + ", its pf reference and record"

// KillSwitch keeps everything but KillSwitchRules from leaving the device with
// a pf anchor and its tables, pf enabled by a reference of its own. The
// anchor and the reference stay when the process dies; a fresh kill switch's
// Close removes them.
//
// Unlike the guard it doesn't look for the other ways past its anchor (quick
// passes above the hook, earlier anchors): the guard's anchor sorts before it
// on purpose.
type KillSwitch struct {
	mu sync.Mutex
	pfEnabler
	own   func() ([]netip.Addr, error)
	sites *sitesPassed

	applied *appliedKillSwitch
	// killStates: pf passes a state without rules.
	killStates bool
	// passed: passedBefore found a rule at the last Apply.
	passed bool
	// uncheckedKilled is the text of the last load whose read-back failed and
	// whose refused states were killed since.
	uncheckedKilled string
	closed          bool
}

// appliedKillSwitch's listed is the anchor's rules as pfctl listed them after
// the load.
type appliedKillSwitch struct {
	rules        KillSwitchRules
	table, noDNS []netip.Prefix
	listed       []string
	text         string
}

func (a *appliedKillSwitch) allows(addr netip.Addr) bool {
	return slices.ContainsFunc(a.table, func(p netip.Prefix) bool { return p.Contains(addr) })
}

func NewKillSwitch() *KillSwitch {
	k := newKillSwitch(execPfctl{path: pfctlPath, timeout: pfctlTimeout},
		tokenStore{dir: netcfg.StateDir, boot: trusteddir.BootSession, record: killSwitchRecord, header: killSwitchHeader}, hostAddrs)
	k.sites = &passedSites
	return k
}

// SetDirectTimeout does nothing: pf can't expire Direct.
func (k *KillSwitch) SetDirectTimeout(time.Duration) {}

func newKillSwitch(pf pfctl, tokens tokenStore, own func() ([]netip.Addr, error)) *KillSwitch {
	k := &KillSwitch{own: own, sites: &sitesPassed{}, pfEnabler: pfEnabler{pf: pf, tokens: tokens, hookInserts: hookInserts.Load()}}
	k.stale = func() { k.killStates = true }
	return k
}

// Apply leaves what was there when a load fails (one pf transaction).
func (k *KillSwitch) Apply(ctx context.Context, r KillSwitchRules) (err error) {
	tuns := slices.DeleteFunc([]string{r.TUN, r.SitesTUN}, func(tun string) bool { return tun == "" })
	for _, tun := range tuns {
		if !validInterface.MatchString(tun) {
			return fmt.Errorf("firewall: TUN %q isn't an interface name", tun)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return errKillSwitchClosed
	}
	k.sites.mu.Lock()
	defer k.sites.mu.Unlock()
	defer func() { err = killSwitchUnsupported(err) }()
	main, overridden, err := k.ensureHook(ctx)
	if err != nil {
		return err
	}
	// The learned ways' rules keep no state.
	learnedOnly := k.applied != nil && k.applied.rules.equalButLearned(r) && k.intact(ctx, k.applied)
	passed := passedBefore(main, tuns)
	k.killStates = k.killStates || k.passed && passed == nil // the rule is gone, not the states it made
	k.passed = passed != nil
	overridden = errors.Join(overridden, passed)
	if a := k.applied; a == nil || !a.rules.Equal(r) || !k.intact(ctx, a) {
		k.applied = nil
		a, loaded, err := k.load(ctx, r)
		if err != nil && loaded {
			// pf took the text, so enforce it and kill the states its table
			// refuses. It isn't recorded as applied, so the next Apply loads
			// it again, but kills again only for another text (or pf found
			// stale): killing every 10 s would cut the TUN's flows and the
			// direct upstreams' TCP DNS, which the table doesn't hold.
			if a.text != k.uncheckedKilled {
				k.killStates = true
			}
			after, eerr := k.enable(ctx)
			if eerr != nil {
				return errors.Join(err, eerr, after)
			}
			var kerr error
			if k.killStates {
				if kerr = killStates(ctx, k.pf, k.own, a.allows, true, "the kill switch refuses"); kerr == nil {
					k.killStates, k.uncheckedKilled = false, a.text
				}
			}
			return fmt.Errorf("%w: %w", ErrKillSwitchInPlace, errors.Join(overridden, err, kerr, after))
		}
		if err != nil {
			return err
		}
		k.applied, k.uncheckedKilled = a, ""
		k.killStates = k.killStates || !learnedOnly
	}
	after, err := k.enable(ctx)
	if err == nil && k.killStates {
		if err = killStates(ctx, k.pf, k.own, k.applied.allows, true, "the kill switch refuses"); err == nil {
			k.killStates = false
		}
	}
	if err == nil {
		if serr := errors.Join(overridden, k.checkSkipped(ctx, tuns)); serr != nil {
			if after == nil {
				return fmt.Errorf("%w: %w", ErrKillSwitchOverridden, serr)
			}
			// Not ErrKillSwitchOverridden: the agent would hold off the retry
			// that releases or reads pf's reference (after) with it.
			return fmt.Errorf("%w: %w", ErrKillSwitchInPlace, errors.Join(serr, after))
		}
	}
	return errors.Join(err, after)
}

// passedBefore fails when a rule of the main ruleset above the hook lets
// outgoing packets go before the kill switch sees them (lo0's and the TUNs' it
// passes anyway): another program's, which the hook went in after. pfctl prints
// the direction, `quick` and the interface first.
func passedBefore(main []byte, tuns []string) error {
	for _, l := range mainUpToHook(main) {
		f := strings.Fields(l)
		q := slices.Index(f, "quick")
		if q < 0 || f[0] != "pass" || f[1] == "in" {
			continue
		}
		if len(f) > q+2 && f[q+1] == "on" && (f[q+2] == "lo0" || slices.Contains(tuns, f[q+2])) {
			continue
		}
		return fmt.Errorf("firewall: pf lets packets out by `%s` before the kill switch sees them", l)
	}
	return nil
}

// checkSkipped fails when pf skips an interface but lo0 and the TUNs. It only
// reports: a skip is someone else's pf.conf.
func (k *KillSwitch) checkSkipped(ctx context.Context, tuns []string) error {
	skipped, err := readSkipped(ctx, k.pf)
	if err != nil {
		return err
	}
	skipped = slices.DeleteFunc(skipped, func(n string) bool { return n == "lo0" || slices.Contains(tuns, n) })
	if len(skipped) == 0 {
		return nil
	}
	return fmt.Errorf("firewall: pf skips %s (`set skip on`), so the kill switch never sees its packets", strings.Join(skipped, ", "))
}

// load reports loaded once pf took the load, whatever the read-back found; if
// that failed, a holds what was loaded, without a listing.
func (k *KillSwitch) load(ctx context.Context, r KillSwitchRules) (a *appliedKillSwitch, loaded bool, err error) {
	var b lists.Builder
	b.AddSet(r.Allow)
	b.AddSet(r.Direct)
	all, _ := b.Build()
	table, upstreams := all.Prefixes(), killSwitchUpstreams(r.Upstreams)
	var noDNS []netip.Prefix
	if r.NoDNS != nil {
		noDNS = r.NoDNS.Prefixes()
	}
	rules := killSwitchRules(r, upstreams)
	text := tableDef(killSwitchNoDNS, noDNS) + tableDef(killSwitchSites, k.sites.addrs) + tableText(killSwitchTable, table, rules)
	if _, err := k.pf.run(ctx, []byte(text), "-a", KillSwitchAnchor, "-f", "-", "-o", "none"); err != nil {
		return nil, false, fmt.Errorf("firewall: load the kill switch: %w", err)
	}
	k.sites.pf = k.pf
	unchecked := &appliedKillSwitch{rules: r, table: table, noDNS: noDNS, text: text}
	listed, err := k.listRules(ctx)
	if err != nil {
		return unchecked, true, err
	}
	if err := checkListed(listed, rules, "kill switch"); err != nil {
		return unchecked, true, err
	}
	got := map[string][]netip.Prefix{}
	for name, want := range map[string][]netip.Prefix{killSwitchTable: table, killSwitchNoDNS: noDNS, killSwitchSites: k.sites.addrs} {
		if got[name], err = listTable(ctx, k.pf, KillSwitchAnchor, name, true, "kill switch"); err != nil {
			return unchecked, true, err
		}
		if !slices.Equal(got[name], sortedPrefixes(slices.Clone(want))) {
			return unchecked, true, fmt.Errorf("firewall: pf's table %s holds %d entries unlike the %d loaded", name, len(got[name]), len(want))
		}
	}
	return &appliedKillSwitch{rules: r, table: got[killSwitchTable], noDNS: got[killSwitchNoDNS], listed: listed, text: text}, true, nil
}

func (k *KillSwitch) listRules(ctx context.Context) ([]string, error) {
	b, _, err := rulesOf(ctx, k.pf, KillSwitchAnchor, false)
	if err != nil {
		return nil, err
	}
	return readLines(b)
}

func (k *KillSwitch) intact(ctx context.Context, a *appliedKillSwitch) bool {
	listed, err := k.listRules(ctx)
	if err != nil || !slices.Equal(listed, a.listed) {
		return false
	}
	table, err := listTable(ctx, k.pf, KillSwitchAnchor, killSwitchTable, true, "kill switch")
	if err != nil || !slices.Equal(table, a.table) {
		return false
	}
	sites, err := listTable(ctx, k.pf, KillSwitchAnchor, killSwitchSites, true, "kill switch")
	if err != nil || !slices.Equal(sites, k.sites.addrs) {
		return false
	}
	noDNS, err := listTable(ctx, k.pf, KillSwitchAnchor, killSwitchNoDNS, true, "kill switch")
	return err == nil && slices.Equal(noDNS, a.noDNS)
}

// Close flushes the anchor before releasing the reference, so pf is never left
// off with the anchor meant to be in place.
func (k *KillSwitch) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil
	}
	k.sites.mu.Lock()
	defer k.sites.mu.Unlock()
	ctx := context.Background()
	k.applied = nil
	err := flushAnchor(ctx, k.pf, KillSwitchAnchor, true, "kill switch", killSwitchTable, killSwitchNoDNS, killSwitchSites)
	if errors.Is(err, errNoPfctl) {
		err = k.forget()
	} else if err == nil {
		err = k.releaseAll(ctx)
	}
	if err != nil {
		return killSwitchUnsupported(err)
	}
	k.closed, k.sites.pf = true, nil
	return nil
}

func killSwitchUnsupported(err error) error {
	if errors.Is(err, errNoPfctl) {
		return fmt.Errorf("%w: %w", ErrKillSwitchUnsupported, err)
	}
	return err
}

// killSwitchUpstreams leaves link-local ones out: pf can't name them without
// their interface, and allow_local_network lets them out.
func killSwitchUpstreams(ups []netip.AddrPort) []netip.AddrPort {
	var out []netip.AddrPort
	for _, ap := range ups {
		a := ap.Addr().Unmap().WithZone("")
		if !a.IsLinkLocalUnicast() && !a.IsUnspecified() && ap.Port() != 0 {
			out = append(out, netip.AddrPortFrom(a, ap.Port()))
		}
	}
	slices.SortFunc(out, func(a, b netip.AddrPort) int { return a.Compare(b) })
	return slices.Compact(out)
}

// killSwitchRules are the anchor's rules, in order:
//
//	pass out quick on lo0 all no state
//	pass out quick on <utun> all no state                                             (connected only; and on the direct sites')
//	block return out quick proto { tcp, udp } from any to <thinkpol_killswitch_nodns> port 53
//	block return out quick proto { tcp, udp } from any to <thinkpol_killswitch_nodns> port 853
//	pass out quick from any to <thinkpol_killswitch> no state
//	pass out quick proto { tcp, udp } from any to <upstream> port <its port> no state (each upstream)
//	pass out quick inet proto udp from any port <from> to <address> port <port> user root no state (each learned way; or tcp, or from any port)
//	pass out quick inet proto { tcp, udp } from any to <thinkpol_sites> user root no state (with the direct sites' utun)
//	pass out quick inet proto udp from any port 68 to any port 67 no state            (DHCPv4)
//	pass out quick inet6 proto udp from any port 546 to { ff02::1:2, fe80::/10 } port 547 no state (DHCPv6, two rules)
//	pass out quick inet6 proto ipv6-icmp all icmp6-type { 133, 134, 135, 136, 137 } no state
//	pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state
//	block return out quick all
//
// pf can't match a hop limit, so neighbour discovery passes to any destination
// by its ICMPv6 type (a router could forward it), and MLD only to multicast.
func killSwitchRules(r KillSwitchRules, upstreams []netip.AddrPort) []guardRule {
	pass := func(w ...string) []string { return append([]string{"pass", "out", "quick"}, w...) }
	rules := []guardRule{{"pass out quick on lo0 all no state", 1, pass("on", "lo0")}}
	for _, tun := range []string{r.TUN, r.SitesTUN} {
		if tun != "" {
			rules = append(rules, guardRule{"pass out quick on " + tun + " all no state", 1, pass("on", tun)})
		}
	}
	noDNS := "<" + killSwitchNoDNS + ">"
	block := []string{"block", "return", "out", "quick", noDNS}
	rules = append(rules,
		guardRule{"block return out quick proto { tcp, udp } from any to " + noDNS + " port 53", 2, slices.Concat(block, []string{"53"})},
		guardRule{"block return out quick proto { tcp, udp } from any to " + noDNS + " port 853", 2, slices.Concat(block, []string{"853"})},
		guardRule{"pass out quick from any to <" + killSwitchTable + "> no state", 1, pass("<" + killSwitchTable + ">")})
	for _, u := range upstreams {
		a, p := u.Addr().String(), strconv.Itoa(int(u.Port()))
		rules = append(rules, guardRule{"pass out quick proto { tcp, udp } from any to " + a + " port " + p + " no state", 2, pass(a, "port", p)})
	}
	for _, l := range r.Learned {
		proto, a, p := "udp", l.To.Addr().String(), strconv.Itoa(int(l.To.Port()))
		if l.TCP {
			proto = "tcp"
		}
		from, words := "", pass("inet", proto)
		if l.From != 0 {
			from = " port " + strconv.Itoa(int(l.From))
			words = append(words, strconv.Itoa(int(l.From)))
		}
		rules = append(rules, guardRule{"pass out quick inet proto " + proto + " from any" + from + " to " + a + " port " + p + " user root no state", 1,
			append(words, a, p, "user")})
	}
	if sites := "<" + killSwitchSites + ">"; r.SitesTUN != "" {
		rules = append(rules, guardRule{"pass out quick inet proto { tcp, udp } from any to " + sites + " user root no state", 2, pass("inet", sites, "user")})
	}
	return append(rules,
		guardRule{"pass out quick inet proto udp from any port 68 to any port 67 no state", 1, pass("inet", "udp", "67")},
		guardRule{"pass out quick inet6 proto udp from any port 546 to { ff02::1:2, fe80::/10 } port 547 no state", 2, pass("inet6", "udp", "547")},
		guardRule{"pass out quick inet6 proto ipv6-icmp all icmp6-type { 133, 134, 135, 136, 137 } no state", 5, pass("inet6", "icmp6-type")},
		guardRule{"pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state", 4, pass("inet6", "ff00::/8", "icmp6-type")},
		guardRule{"block return out quick all", 1, []string{"block", "return", "out", "quick"}},
	)
}
