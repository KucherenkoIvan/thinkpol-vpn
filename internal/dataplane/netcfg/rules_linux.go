//go:build linux && !android

package netcfg

import (
	"context"
	"errors"
	"fmt"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func (c *linuxConfigurator) ownKernelRules() ([]rawRule, error) {
	return c.own(dumpAllRules(c.rules))
}

func (c *linuxConfigurator) own(rules []rawRule, err error) ([]rawRule, error) {
	if err != nil {
		return nil, err
	}
	var out []rawRule
	for _, r := range rules {
		if r.protocol == c.proto {
			out = append(out, r)
		}
	}
	return out, nil
}

// removeOwnRules deletes until two dumps in a row show none: a dump can skip a
// rule, and a failed one says nothing. It doesn't need dumps that agree, so
// others' rule changes can't stop it. A rule a dump repeats is deleted twice,
// which is harmless: a delete carries our protocol, so it can only take
// another rule of ours. Once nothing is left, earlier errors no longer matter.
func removeOwnRules(dumpOwn func() ([]rawRule, error), del func(rawRule) error) error {
	var errs []error
	empty := 0
	for i := range removeDumps {
		rules, err := dumpOwn()
		if err != nil {
			errs = append(errs, err)
			empty = 0
			continue
		}
		if len(rules) == 0 {
			if empty++; empty == 2 || i == removeDumps-1 {
				return nil
			}
			continue
		}
		empty = 0
		if i == removeDumps-1 {
			errs = append(errs, fmt.Errorf("%w after %d dumps", errRulesLeft, removeDumps))
			break
		}
		for _, kr := range rules {
			if err := del(kr); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// removeDumps leaves room for dumpRetries rounds of deletes and the two empty
// dumps that end them.
const removeDumps = dumpRetries + 2

var errRulesLeft = errors.New("netcfg: remove rules: rules of ours still listed")

func (c *linuxConfigurator) reconcileRules(ctx context.Context, want []Rule, have []rawRule, u *undoLog) error {
	present, surplus := surplusRules(want, have)
	for _, kr := range surplus {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.delKernelRule(kr, u); err != nil {
			return err
		}
	}
	var added []Rule
	for _, r := range want {
		if present[r] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.addKernelRule(r, u); err != nil {
			return err
		}
		present[r] = true
		added = append(added, r)
	}
	if len(added) == 0 {
		return nil
	}
	return c.checkAddedRules(added)
}

// surplusRules decides once per distinct message: a second delete of a message
// already gone removes the next rule it matches, which can be a kept one with
// more selectors (RR54). So one copy of a real duplicate (an add without
// NLM_F_EXCL) stays: a kept rule's until Close, a surplus one's until the next
// Apply.
func surplusRules(want []Rule, have []rawRule) (present map[Rule]bool, surplus []rawRule) {
	wanted := make(map[Rule]bool, len(want))
	for _, r := range want {
		wanted[r] = true
	}
	present = make(map[Rule]bool, len(have))
	seen := make(map[string]bool, len(have))
	for _, kr := range have {
		key := string(withoutReportedFlags(kr.msg))
		if seen[key] {
			continue
		}
		seen[key] = true
		if r, ok := asRule(kr); ok && wanted[r] && !present[r] {
			present[r] = true
			continue
		}
		surplus = append(surplus, kr)
	}
	return present, surplus
}

// errOldKernel is a kernel that drops a rule's protocol (before Linux 4.17):
// its rules can't be told from anyone else's.
var errOldKernel = fmt.Errorf("netcfg: policy rules need Linux 4.17 or later (rule protocols): %w", errors.ErrUnsupported)

// errNotReadBack: taken as is, every Apply would replace that rule.
var errNotReadBack = errors.New("netcfg: a rule just added doesn't read back as added (changed or deleted meanwhile, or an attribute this kernel reports that netcfg doesn't read)")

func (c *linuxConfigurator) checkAddedRules(added []Rule) error {
	have, err := dumpAllRules(c.rules)
	stray, err := c.judgeAdded(added, have, err)
	var errs []error
	for _, kr := range stray {
		if err := sendRule(c.rules, unix.RTM_DELRULE, 0, kr.msg); err != nil && !gone(err) {
			errs = append(errs, fmt.Errorf("netcfg: remove stray rule %v: %w", kr.rule, err))
		}
	}
	return errors.Join(append([]error{err}, errs...)...)
}

// judgeAdded returns the rules to delete from a kernel that dropped our
// protocol, with errOldKernel.
//
// When rules kept changing through the dumps (errDumpsDisagree), the adds go
// unjudged only once protoKept is set: failing would undo a whole Apply for
// others' churn, and the next Apply replaces a rule that doesn't read back.
// Until then the Apply fails: on a kernel before 4.17 the rules would stay
// without our protocol, Close would not see them as ours, and every later
// Apply would fail with ErrConflict.
func (c *linuxConfigurator) judgeAdded(added []Rule, have []rawRule, dumpErr error) ([]rawRule, error) {
	if c.protoKept && errors.Is(dumpErr, errDumpsDisagree) {
		return nil, nil
	}
	if dumpErr != nil {
		return nil, dumpErr
	}
	withProto := rulesWith(have, c.proto)
	if stray := strayRules(added, have, withProto, c.proto); len(stray) > 0 {
		return stray, errOldKernel
	}
	for _, r := range added {
		if !withProto[r] {
			return nil, fmt.Errorf("%w: %v", errNotReadBack, r)
		}
	}
	c.protoKept = true
	return nil, nil
}

func rulesWith(have []rawRule, proto netlink.RouteProtocol) map[Rule]bool {
	out := make(map[Rule]bool)
	for _, kr := range have {
		if r, ok := asRule(kr); ok && kr.protocol == proto {
			out[r] = true
		}
	}
	return out
}

// strayRules are what a kernel that drops rule protocols made of added.
func strayRules(added []Rule, have []rawRule, withProto map[Rule]bool, proto netlink.RouteProtocol) []rawRule {
	missing := make(map[Rule]bool)
	for _, r := range added {
		if !withProto[r] {
			missing[r] = true
		}
	}
	var out []rawRule
	for _, kr := range have {
		if r, ok := asRule(kr); ok && kr.protocol != proto && missing[r] {
			out = append(out, kr)
			delete(missing, r) // one each: a foreign twin may be someone else's
		}
	}
	return out
}

// asRule is false for a rule netcfg couldn't have added.
func asRule(kr rawRule) (Rule, bool) {
	hr := kr.rule
	r := Rule{
		Family:                hr.Family,
		Priority:              hr.Priority,
		Src:                   hr.Src,
		Dst:                   hr.Dst,
		Proto:                 hr.Proto,
		SrcPort:               hr.SrcPort,
		DstPort:               hr.DstPort,
		UID:                   hr.UID,
		Oif:                   hr.Oif,
		Table:                 hr.Table,
		Mark:                  hr.Mark,
		Invert:                hr.Invert,
		SuppressDefaultRoutes: hr.SuppressPrefixlen == 0,
	}
	if r.Table == unix.RT_TABLE_MAIN {
		r.Table = 0
	}
	return r, !hr.Other && kr.action == unix.FR_ACT_TO_TBL
}

func (c *linuxConfigurator) addKernelRule(r Rule, u *undoLog) error {
	msg := ruleMsg(r, c.proto)
	if err := sendRule(c.rules, unix.RTM_NEWRULE, unix.NLM_F_CREATE|unix.NLM_F_EXCL, msg); err != nil {
		if exists(err) {
			return fmt.Errorf("%w: rule %v: the same rule is there already", ErrConflict, r)
		}
		return fmt.Errorf("netcfg: add rule %v: %w", r, err)
	}
	u.push(func() error {
		if err := sendRule(c.rules, unix.RTM_DELRULE, 0, msg); err != nil && !gone(err) {
			return fmt.Errorf("netcfg: remove rule %v: %w", r, err)
		}
		return nil
	})
	return nil
}

// delKernelRule sends the rule's message back. Its undo is done if such a rule
// is there again (EEXIST), whoever added it.
func (c *linuxConfigurator) delKernelRule(kr rawRule, u *undoLog) error {
	err := sendRule(c.rules, unix.RTM_DELRULE, 0, kr.msg)
	if gone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("netcfg: remove rule %v: %w", kr.rule, err)
	}
	u.push(func() error {
		if err := sendRule(c.rules, unix.RTM_NEWRULE, unix.NLM_F_CREATE|unix.NLM_F_EXCL, kr.msg); err != nil && !exists(err) {
			return fmt.Errorf("netcfg: restore rule %v: %w", kr.rule, err)
		}
		return nil
	})
	return nil
}
