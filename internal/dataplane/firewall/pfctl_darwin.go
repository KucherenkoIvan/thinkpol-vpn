package firewall

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/lists"
)

// The anchor hangs under the main ruleset's `anchor "com.apple/*"`, from
// /etc/pf.conf, which the system loads at boot without enabling pf. Its name
// sorts before Apple's own anchors there (200.AirDrop,
// 250.ApplicationFirewall): pf evaluates them in name order.
const (
	GuardAnchor = "com.apple/000.thinkpol"
	exemptTable = "thinkpol_exempt6"
	appleHook   = `"com.apple/*"`
	appleAnchor = "com.apple"
)

const pfctlPath = "/sbin/pfctl"

// pfctlTimeout: a country-sized table loads in well under it.
const pfctlTimeout = 15 * time.Second

// pfOutput carries the pid because pf lists a reference by the process that
// took it.
type pfOutput struct {
	stdout, stderr []byte
	pid            int
}

// A failure that means there is no pfctl at all wraps errNoPfctl. A failed
// run's output is returned with the error.
type pfctl interface {
	run(ctx context.Context, stdin []byte, args ...string) (pfOutput, error)
	// insertHook adds `anchor "com.apple/*" all` after the main ruleset's
	// other rules and changes none of them. pfctl can't: it only replaces a
	// ruleset whole.
	insertHook() error
}

type execPfctl struct {
	path    string
	timeout time.Duration
}

func (x execPfctl) run(ctx context.Context, stdin []byte, args ...string) (pfOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, x.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, x.path, args...)
	cmd.Env = []string{"LC_ALL=C"} // the output parsed below is the C locale's
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	name := "pfctl " + strings.Join(args, " ")
	if err := cmd.Start(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return pfOutput{}, fmt.Errorf("%w: %s: %w", errNoPfctl, x.path, err)
		}
		return pfOutput{}, fmt.Errorf("firewall: %s: %w", name, err)
	}
	out := pfOutput{pid: cmd.Process.Pid}
	err := cmd.Wait()
	out.stdout, out.stderr = stdout.Bytes(), stderr.Bytes()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out, fmt.Errorf("firewall: %s: no answer within %v", name, x.timeout)
	case err != nil:
		return out, fmt.Errorf("firewall: %s: %w%s", name, err, detail(out.stderr))
	}
	return out, nil
}

// inputLine is how pfctl names a line of its input, "stdin:5:". Redacting an
// error's addresses would take the two colons for an IPv6 address.
var inputLine = regexp.MustCompile(`\bstdin:([0-9]+):`)

func detail(stderr []byte) string {
	l := lines(stderr)
	if len(l) == 0 {
		return ""
	}
	s := inputLine.ReplaceAllString(strings.Join(l, "; "), "stdin line $1:")
	if len(s) > detailMax {
		// Back to a space: a word cut through (an address) would escape the
		// redaction of addresses whoever logs this does.
		s = s[:detailMax]
		s = s[:max(strings.LastIndexByte(s, ' '), 0)] + "..."
	}
	return ": " + s
}

const detailMax = 300

// lines drops the error of a listing cut short by a line too long to read;
// readLines tells it.
func lines(b []byte) []string {
	l, _ := readLines(b)
	return l
}

func readLines(b []byte) ([]string, error) {
	return scanLines(b, true)
}

// rawLines keeps the white space a line ends in, a `\r` included.
func rawLines(b []byte) ([]string, error) {
	return scanLines(b, false)
}

func scanLines(b []byte, trim bool) ([]string, error) {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	sc.Split(scanLF)
	for sc.Scan() {
		l := sc.Text()
		if t := strings.TrimSpace(l); t != "" && !altqChatter(t) {
			if trim {
				l = t
			}
			out = append(out, l)
		}
	}
	if err := sc.Err(); err != nil {
		return out, fmt.Errorf("firewall: pfctl's listing cut at line %d: %w", len(out)+1, err)
	}
	return out, nil
}

// scanLF is bufio.ScanLines without its dropping a `\r` before the "\n".
func scanLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// altqChatter matches the two lines pfctl prints when the kernel has no ALTQ
// exactly: a rule's label, an anchor's or a process's name may hold "ALTQ".
func altqChatter(l string) bool {
	return l == "No ALTQ support in kernel" || l == "ALTQ related functions disabled"
}

// pfctl's answers of absence, each a line alone on its stream; all but
// answerNoRuleset recorded on a Mac (testdata/pfctl/recorded-*).
const (
	// answerNoAnchor: `-a ANCHOR -s rules`, on stderr.
	answerNoAnchor = "pfctl: DIOCGETRULES: Invalid argument"
	// answerNoTable: `-t TABLE -T show`, a missing anchor's table included, on
	// stderr.
	answerNoTable = "pfctl: Table does not exist."
	// answerNoRuleset: ENOENT of a table command, on stderr (from pfctl's
	// source; unrecorded).
	answerNoRuleset = "pfctl: Anchor or Ruleset does not exist."
	// answerNoReferences: `-s References`, in place of its header, on stdout.
	answerNoReferences = "No pf starter references held"
)

// answerNoAnchors is what `-a PATH -s Anchors` answers on stderr for a missing
// anchor. From pfctl's source, which then exits 0; both unrecorded.
func answerNoAnchors(path string) string {
	return "Anchor '" + path + "' not found."
}

func onlyLine(b []byte, want string) bool {
	l, err := readLines(b)
	return err == nil && len(l) == 1 && l[0] == want
}

// AnchorMissing says stderr is pfctl's answer to `-a ANCHOR -s rules` for an
// anchor that doesn't exist, and nothing else. That `-v` answers the same is
// unrecorded.
func AnchorMissing(stderr []byte) bool {
	return onlyLine(stderr, answerNoAnchor)
}

// noTable accepts both answers: macOS gives ESRCH's even for a missing
// anchor's table, and pfctl's source has another for ENOENT.
func noTable(stderr []byte) bool {
	return onlyLine(stderr, answerNoTable) || onlyLine(stderr, answerNoRuleset)
}

type hook int

const (
	hookMissing hook = iota // no `anchor "com.apple/*"` that every outgoing packet reaches
	// hookBypassed: a `pass ... quick` above it can end evaluation first. It
	// is for diagnostics only, and says nothing of the anchors above the hook;
	// checkBypass judges what gets past the hook.
	hookBypassed
	hookOK
)

func hooked(rules []byte) hook {
	bypassed := false
	for _, l := range lines(rules) {
		f := strings.Fields(l)
		if isHook(f) {
			if bypassed {
				return hookBypassed
			}
			return hookOK
		}
		if endsEvaluation(f, false) {
			bypassed = true
		}
	}
	return hookMissing
}

// isHook doesn't take a hook narrowed by `in`, `on en0` or `inet`: it doesn't
// see every outgoing packet.
func isHook(f []string) bool {
	return len(f) >= 2 && f[0] == "anchor" && f[1] == appleHook && (len(f) == 2 || len(f) == 3 && f[2] == "all")
}

// reachesIPv6Out says a rule could match an outgoing IPv6 packet. at is where
// pfctl prints the direction. pfctl prints the family before the protocol and
// the addresses; a word after them (an unquoted `tag inet`), or inside
// parentheses before them (`log (all, to pflog1)`), is no family.
func reachesIPv6Out(f []string, at int) bool {
	if len(f) > at && f[at] == "in" {
		return false
	}
	depth := 0
	for _, w := range f {
		if depth == 0 {
			switch w {
			case "inet":
				return false
			case "inet6", "proto", "from", "to", "all":
				return true
			}
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
	}
	return true
}

// endsEvaluation: inside a quick anchor any pass ends it, since pf stops after
// a quick anchor once a rule in it matched.
func endsEvaluation(f []string, inQuick bool) bool {
	return len(f) >= 2 && f[0] == "pass" && (inQuick || slices.Contains(f, "quick")) && reachesIPv6Out(f, 1)
}

// anchorRule reads l as an anchor rule. name is "" for an anonymous anchor or
// a name the guard can't read. pfctl prints a `"` in a name as it is (`anchor
// 'a"b'` lists as `anchor "a"b" all`), and nothing quoted after the name, so
// any further `"` means an unreadable one. An anchor call with a label fails
// closed that way too. Other kinds (`scrub-anchor`, `nat-anchor`) evaluate no
// pass.
func anchorRule(l string) (name string, rest []string, ok bool) {
	after, ok := strings.CutPrefix(l, "anchor")
	if !ok || after != "" && after[0] != ' ' && after[0] != '\t' {
		return "", nil, false
	}
	after = strings.TrimLeft(after, " \t")
	quoted, found := strings.CutPrefix(after, `"`)
	if !found {
		return "", strings.Fields(after), true
	}
	name, tail, closed := strings.Cut(quoted, `"`)
	if !closed || tail != "" && tail[0] != ' ' && tail[0] != '\t' {
		return "", nil, true
	}
	rest = strings.Fields(tail)
	if slices.ContainsFunc(rest, func(w string) bool { return strings.Contains(w, `"`) }) {
		return "", nil, true
	}
	return name, rest, true
}

// anchorCall's path is absolute, without a leading `/`; wildcard means each of
// its children in turn.
type anchorCall struct {
	path     string
	wildcard bool
}

// resolveAnchor places name, an anchor rule's in the ruleset at base ("" for
// the main one): pf prints it relative to that ruleset (one `../` per level
// up), or absolute after a `/`, with `/*` (`*` alone below the main ruleset)
// when the rule evaluates the children. From OpenBSD's pf_anchor_copyout,
// which XNU's pf has; unverified on a Mac.
func resolveAnchor(base, name string) (c anchorCall, ok bool) {
	if name == "*" && base != "" {
		name, c.wildcard = "", true
	} else if n, cut := strings.CutSuffix(name, "/*"); cut {
		name, c.wildcard = n, true
	}
	if abs, cut := strings.CutPrefix(name, "/"); cut {
		c.path = abs
	} else {
		for {
			up, cut := strings.CutPrefix(name, "../")
			if !cut {
				break
			}
			if base == "" {
				return anchorCall{}, false
			}
			base, name = base[:max(strings.LastIndexByte(base, '/'), 0)], up
		}
		if name == "" && (base == "" || !c.wildcard) {
			return anchorCall{}, false
		}
		c.path = strings.Trim(base+"/"+name, "/")
	}
	if !nameable(c.path) {
		return anchorCall{}, false
	}
	return c, true
}

// nameable says `pfctl -a path` reads the anchor at path. pf's names may hold
// a `*`, but pfctl takes a trailing one off -a's name and reads another
// anchor; `-s Anchors` ends a line right after the name, so white space there
// may be the name's or the listing's.
func nameable(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.Contains(part, "*") ||
			strings.TrimRightFunc(part, unicode.IsSpace) != part {
			return false
		}
	}
	return true
}

// childAnchors reads `pfctl -a PATH -s Anchors`, which lists in the order pf
// evaluates. Only the two-space indent and the "\n" come off: a name may hold
// spaces or a `*`, which the walk judges (nameable). A newline in a name shows
// as a repeated child or as a line not under path.
func childAnchors(path string, out pfOutput, runErr error) ([]string, error) {
	listed, err := rawLines(out.stdout)
	if err == nil && len(listed) == 0 && onlyLine(out.stderr, answerNoAnchors(path)) {
		return nil, nil
	}
	if runErr != nil {
		return nil, runErr
	}
	if err != nil {
		return nil, err
	}
	if said, err := readLines(out.stderr); err != nil || len(said) > 0 {
		return nil, fmt.Errorf("firewall: pfctl -a %s -s Anchors: unexpected stderr%s", path, detail(out.stderr))
	}
	var children []string
	for _, l := range listed {
		p, indented := strings.CutPrefix(l, "  ")
		child, ok := strings.CutPrefix(p, path+"/")
		if !indented || !ok || child == "" || strings.Contains(child, "/") {
			return nil, fmt.Errorf("firewall: pfctl -a %s -s Anchors lists %q, not an anchor under it", path, l)
		}
		children = append(children, p)
	}
	return children, nil
}

// SkippedNames reads `pfctl -s Interfaces -v`, lo0 included: pf evaluates no
// rule for a skipped interface's packets, and `-s rules` doesn't show it.
func SkippedNames(ifaces []byte) ([]string, error) {
	ls, err := readLines(ifaces)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range ls {
		f := strings.Fields(l)
		if len(f) == 2 && f[1] == "(skip)" {
			out = append(out, f[0])
		}
	}
	return out, nil
}

// readSkipped fails on a listing without lo0: every Mac lists it, skipped or
// not, so such a listing proves nothing.
func readSkipped(ctx context.Context, pf pfctl) ([]string, error) {
	out, err := pf.run(ctx, nil, "-s", "Interfaces", "-v")
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(lines(out.stdout), func(l string) bool {
		f := strings.Fields(l)
		return len(f) > 0 && f[0] == "lo0"
	}) {
		return nil, errors.New("firewall: pfctl -s Interfaces -v lists no lo0")
	}
	return SkippedNames(out.stdout)
}

func mainUpToHook(rules []byte) []string {
	ls := lines(rules)
	for i, l := range ls {
		if isHook(strings.Fields(l)) {
			return ls[:i+1]
		}
	}
	return ls
}

// anchorsBefore: the hook evaluates the anchors under com.apple sorted by
// path, so a quick pass in an earlier one ends evaluation before the guard's.
func anchorsBefore(out pfOutput, runErr error) ([]string, error) {
	children, err := childAnchors(appleAnchor, out, runErr)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(children, func(c string) bool { return c >= GuardAnchor }), nil
}

var tokenLine = regexp.MustCompile(`^Token\s*:\s*([0-9]+)$`)

// parseToken looks at both streams.
func parseToken(out pfOutput) (uint64, error) {
	var found []uint64
	for _, l := range append(lines(out.stdout), lines(out.stderr)...) {
		if m := tokenLine.FindStringSubmatch(l); m != nil {
			v, err := strconv.ParseUint(m[1], 10, 64)
			if err != nil || v == 0 {
				return 0, fmt.Errorf("firewall: pfctl -E: bad token %q", m[1])
			}
			found = append(found, v)
		}
	}
	if len(found) != 1 {
		return 0, fmt.Errorf("firewall: pfctl -E: %d tokens in its output, want 1", len(found))
	}
	return found[0], nil
}

func ParsePfEnabled(info []byte) (bool, error) {
	ls, err := readLines(info)
	if err != nil {
		return false, err
	}
	for _, l := range ls {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0] == "Status:" {
			switch f[1] {
			case "Enabled":
				return true, nil
			case "Disabled":
				return false, nil
			}
		}
	}
	return false, errors.New("firewall: pfctl -s info: no Status line")
}

type pfReference struct {
	pid   int
	token uint64
}

// parseReferences reads `pfctl -s References` by the columns its header names:
// a process name may hold spaces, e.g. "618      socketfilterfw
// 9813589183660731843 0 days 00:03:31". Unless understood, a reference's
// absence proves nothing: a Mac never prints a header with no reference under
// it, and a warning on stderr could be about a listing that failed.
func parseReferences(out pfOutput) (refs []pfReference, understood bool) {
	if onlyLine(out.stdout, answerNoReferences) {
		said, err := readLines(out.stderr)
		return nil, err == nil && len(said) == 0
	}
	tokenAt := -1
	sc := bufio.NewScanner(bytes.NewReader(out.stdout))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), " \t\r")
		switch {
		case strings.TrimSpace(l) == "" || altqChatter(strings.TrimSpace(l)):
		case tokenAt < 0:
			f := strings.Fields(l)
			if len(f) > 0 && f[0] == "PID" && slices.Contains(f, "TOKEN") {
				tokenAt = strings.Index(l, "TOKEN")
			}
		default:
			r, ok := referenceAt(l, tokenAt)
			if !ok {
				return nil, false
			}
			refs = append(refs, r)
		}
	}
	return refs, tokenAt >= 0 && len(refs) > 0 && sc.Err() == nil
}

func referenceAt(l string, tokenAt int) (pfReference, bool) {
	f := strings.Fields(l)
	if len(f) == 0 || len(l) <= tokenAt || l[tokenAt] == ' ' || l[tokenAt] == '\t' ||
		tokenAt > 0 && l[tokenAt-1] != ' ' && l[tokenAt-1] != '\t' {
		return pfReference{}, false
	}
	t := strings.Fields(l[tokenAt:])
	pid, err1 := strconv.Atoi(f[0])
	token, err2 := strconv.ParseUint(t[0], 10, 64)
	if err1 != nil || err2 != nil || pid <= 0 || strings.Index(l, f[0]) >= tokenAt {
		return pfReference{}, false
	}
	return pfReference{pid: pid, token: token}, true
}

type reference int

const (
	refGone reference = iota // not listed: released, or dropped by pfctl -d
	refOurs
	refForeign // the value was reused
)

// referenced matches the pid too: a kernel token is an address's hash, so a
// released one can come back as someone else's. A pid can be reused as well,
// so both matching is the best pf can tell.
func referenced(refs []pfReference, t pfToken) reference {
	for _, r := range refs {
		if r.token == t.value {
			if r.pid == t.pid {
				return refOurs
			}
			return refForeign
		}
	}
	return refGone
}

func byPid(refs []pfReference, pid int) (uint64, bool) {
	var found []uint64
	for _, r := range refs {
		if r.pid == pid {
			found = append(found, r.token)
		}
	}
	if len(found) != 1 || found[0] == 0 {
		return 0, false
	}
	return found[0], true
}

func parseTable(show []byte) ([]netip.Prefix, error) { return parseTableOf(show, false) }

// parseTableOf fails on any entry it can't read: it isn't one the guard put
// there. pfctl lists a host without its /128 or /32.
func parseTableOf(show []byte, both bool) ([]netip.Prefix, error) {
	var out []netip.Prefix
	ls, err := readLines(show)
	if err != nil {
		return nil, err
	}
	for _, l := range ls {
		var p netip.Prefix
		var err error
		if strings.Contains(l, "/") {
			p, err = netip.ParsePrefix(l)
		} else {
			var a netip.Addr
			if a, err = netip.ParseAddr(l); err == nil && a.Zone() == "" {
				p = netip.PrefixFrom(a, a.BitLen())
			}
		}
		if err != nil || !p.IsValid() || !p.Addr().Is6() && !both || p.Addr().Is4In6() || p != p.Masked() {
			return nil, fmt.Errorf("firewall: pf's table holds %q", l)
		}
		out = append(out, p)
	}
	return sortedPrefixes(out), nil
}

func sortedPrefixes(ps []netip.Prefix) []netip.Prefix {
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(ps)
}

func parseStateAddrs(states []byte) ([][]netip.Addr, error) { return parseStatesOf(states, false) }

// An end reads "2001:db8::10[51000]" or "192.0.2.2:51000", a translation's in
// parentheses.
func parseStatesOf(states []byte, both bool) ([][]netip.Addr, error) {
	ls, err := readLines(states)
	if err != nil {
		return nil, err
	}
	var out [][]netip.Addr
	for _, l := range ls {
		var addrs []netip.Addr
		for _, f := range strings.Fields(l) {
			f = strings.Trim(f, "(),")
			if i := strings.IndexByte(f, '['); i > 0 {
				f = f[:i]
			} else if i := strings.IndexByte(f, ':'); both && i > 0 && strings.Count(f, ":") == 1 {
				f = f[:i]
			}
			if a, err := netip.ParseAddr(f); err == nil && (a.Is6() || both) && !a.Is4In6() {
				addrs = append(addrs, a.WithZone(""))
			}
		}
		if len(addrs) > 0 {
			out = append(out, addrs)
		}
	}
	return out, nil
}

// exemptPrefixes leaves Mark out, which means nothing to pf: the links' and
// the direct upstream's sockets are bound to the physical interface.
func exemptPrefixes(e routetable.Exempt) []netip.Prefix {
	var b lists.Builder
	for _, r := range e.Ranges6() {
		_ = b.AddRange(r.First, r.Last) // IPv6 already, outside ::ffff:0:0/96
	}
	s, _ := b.Build()
	var out []netip.Prefix
	for _, p := range s.Prefixes() {
		if p.Addr().Is6() {
			out = append(out, p)
		}
	}
	return out
}

// upstreamTargets leaves link-local upstreams out: the exempt table passes
// them whole, and pf couldn't name them without their interface.
func upstreamTargets(e routetable.Exempt) []netip.AddrPort {
	var out []netip.AddrPort
	for _, ap := range e.Upstreams {
		a := ap.Addr().Unmap().WithZone("")
		if a.Is6() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() && ap.Port() != 0 {
			out = append(out, netip.AddrPortFrom(a, ap.Port()))
		}
	}
	slices.SortFunc(out, func(a, b netip.AddrPort) int { return a.Compare(b) })
	return slices.Compact(out)
}

// validInterface lets nothing through that could end a pf rule early. IFNAMSIZ
// is 16 with its NUL.
var validInterface = regexp.MustCompile(`^[a-z][a-z0-9]{0,14}$`)

// guardRule's words are what pfctl's listing of each of the n rules it expands
// into must hold (`icmp6-type { 130, 131 }` expands into one rule per item).
type guardRule struct {
	text  string
	n     int
	words []string
}

// guardRules are the anchor's rules, in order:
//
//	pass out quick on lo0 inet6 all no state
//	pass out quick on <utun> inet6 all no state
//	pass out quick inet6 from any to <thinkpol_exempt6> no state
//	pass out quick inet6 proto { tcp, udp } from any to <upstream> port <its port> no state   (each upstream)
//	pass out quick inet6 proto ipv6-icmp from any to <upstream> icmp6-type { 135, 136 } no state   (each upstream address)
//	pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state
//	block return out quick inet6 all
//
// Stateless: a pass with state would put every tunnelled connection in pf's
// state table, whose limit is 10000 by default. Neighbour discovery mostly
// goes to destinations in the exempt table; types 135 and 136 are for an
// on-link upstream's unicast probes. pf can't match a hop limit, so the
// multicast destination is what keeps MLD on the link.
func guardRules(tun string, upstreams []netip.AddrPort) []guardRule {
	with := func(w ...string) []string { return append([]string{"pass", "out", "quick", "inet6"}, w...) }
	rules := []guardRule{
		{"pass out quick on lo0 inet6 all no state", 1, with("on", "lo0")},
		{"pass out quick on " + tun + " inet6 all no state", 1, with("on", tun)},
		{"pass out quick inet6 from any to <" + exemptTable + "> no state", 1, with("<" + exemptTable + ">")},
	}
	for _, u := range upstreams {
		a, p := u.Addr().String(), strconv.Itoa(int(u.Port()))
		rules = append(rules, guardRule{"pass out quick inet6 proto { tcp, udp } from any to " + a + " port " + p + " no state", 2, with(a, "port", p)})
	}
	var addrs []netip.Addr
	for _, u := range upstreams {
		addrs = append(addrs, u.Addr())
	}
	for _, a := range slices.Compact(addrs) {
		rules = append(rules, guardRule{"pass out quick inet6 proto ipv6-icmp from any to " + a.String() + " icmp6-type { 135, 136 } no state", 2, with(a.String(), "icmp6-type")})
	}
	return append(rules,
		guardRule{"pass out quick inet6 proto ipv6-icmp from any to ff00::/8 icmp6-type { 130, 131, 132, 143 } no state", 4, with("ff00::/8", "icmp6-type")},
		guardRule{"block return out quick inet6 all", 1, []string{"block", "return", "out", "quick", "inet6"}},
	)
}

// anchorText isn't given a `const` table: that would keep pfctl -T from
// changing it, but OpenBSD's pf refuses to change a const table in place, and
// a reload that can't replace it would leave a wider exempt set behind. The
// guard's poll undoes a `-T add` instead.
func anchorText(tun string, exempt []netip.Prefix, upstreams []netip.AddrPort) string {
	return tableText(exemptTable, exempt, guardRules(tun, upstreams))
}

func tableText(name string, prefixes []netip.Prefix, rules []guardRule) string {
	var b strings.Builder
	b.WriteString(tableDef(name, prefixes))
	for _, r := range rules {
		b.WriteString(r.text + "\n")
	}
	return b.String()
}

func tableDef(name string, prefixes []netip.Prefix) string {
	var b strings.Builder
	b.WriteString("table <" + name + "> persist {")
	for i, p := range prefixes {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(" \\\n\t" + p.String())
	}
	b.WriteString(" }\n")
	return b.String()
}

// saneRules is no comparison of text: pfctl prints a rule its own way. A
// refusal quotes the rule as pf listed it, since its order and shape tell why
// pf holds other than what was loaded. It can name an upstream's address:
// whoever logs this error must redact its addresses.
func saneRules(listed []string, tun string, upstreams []netip.AddrPort) error {
	return checkListed(listed, guardRules(tun, upstreams), "guard")
}

func checkListed(listed []string, rules []guardRule, owner string) error {
	i := 0
	for _, r := range rules {
		for range r.n {
			if i >= len(listed) {
				return fmt.Errorf("firewall: pf lists %d rules in the %s's anchor, want more", len(listed), owner)
			}
			f := strings.Fields(listed[i])
			for _, w := range r.words {
				if !slices.Contains(f, w) {
					return fmt.Errorf("firewall: pf lists the %s's rule %d as %q, without %q", owner, i+1, listed[i], w)
				}
			}
			if f[0] == "pass" && !strings.Contains(" "+listed[i]+" ", " no state ") {
				return fmt.Errorf("firewall: pf lists the %s's rule %d as %q, not stateless", owner, i+1, listed[i])
			}
			i++
		}
	}
	if i != len(listed) {
		return fmt.Errorf("firewall: pf lists %d rules in the %s's anchor, want %d", len(listed), owner, i)
	}
	return nil
}
