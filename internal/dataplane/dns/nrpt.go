//go:build darwin || windows || (linux && !android)

package dns

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// The Windows adapter's deciding half, built on every desktop OS so that its
// tests run on each. system_windows.go is the other half.

// nameRule is a rule of Windows' Name Resolution Policy Table (NRPT), as the
// registry holds it.
type nameRule struct {
	version uint32
	// names have a leading dot: the domain and every name under it, so a dot
	// alone is every name.
	names   []string
	servers string
	options uint32
}

// ruleToServers is the option that sends a rule's names to its servers.
const ruleToServers = 0x8

func nameRuleFor(c SystemConfig) nameRule {
	r := nameRule{version: 1, options: ruleToServers}
	if !c.Supplemental {
		r.names = []string{"."}
	} else {
		for _, d := range c.Search {
			r.names = append(r.names, "."+d)
		}
	}
	var servers []string
	for _, a := range c.Servers {
		servers = append(servers, a.WithZone("").String())
	}
	r.servers = strings.Join(servers, ";")
	return r
}

func (r nameRule) equal(o nameRule) bool {
	return r.version == o.version && slices.Equal(r.names, o.names) && r.servers == o.servers && r.options == o.options
}

// winAdapter is a network adapter that is up.
type winAdapter struct {
	servers []netip.Addr
	// hasDefault: a default route leads out of it; metric is the lowest of
	// theirs, the interface's own part included.
	hasDefault bool
	metric     uint32
}

// Where an adapter has no IPv6 server, Windows lists three addresses of this
// range, long withdrawn, that answer nowhere.
var siteLocal = netip.MustParsePrefix("fec0::/10")

// adapterUpstreams are the servers of the adapters that lead to the internet,
// in the order Windows prefers the adapters. Another VPN's own, on an adapter
// without a default route, isn't one.
func adapterUpstreams(adapters []winAdapter, exclude []netip.Addr) []netip.Addr {
	adapters = slices.DeleteFunc(slices.Clone(adapters), func(a winAdapter) bool { return !a.hasDefault })
	slices.SortStableFunc(adapters, func(a, b winAdapter) int { return cmp.Compare(a.metric, b.metric) })
	var out []netip.Addr
	for _, a := range adapters {
		for _, s := range a.servers {
			if !siteLocal.Contains(s.WithZone("")) && !slices.Contains(exclude, s) && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

type windowsHost interface {
	// rule is thinkpol's own, zero when there is none.
	rule() (nameRule, error)
	writeRule(nameRule) error
	// policyRules: Group Policy has a rule table, and Windows then ignores
	// every other rule.
	policyRules() (bool, error)
	removeRule() error
	adapters() ([]winAdapter, error)
	// watch tells of changes to the default routes.
	watch(ctx context.Context) (<-chan struct{}, error)
}

const (
	// The rule and Group Policy's are looked at this often; the servers too,
	// whatever the watch said.
	windowsCheckEvery = 30 * time.Second
	// windowsSettle gathers a burst of changes into one check.
	windowsSettle = 200 * time.Millisecond
)

var errPolicyRules = errors.New("this machine's Group Policy has name resolution rules, so Windows ignores thinkpol's")

type windowsDNS struct {
	host windowsHost
	stop context.CancelFunc
	done chan struct{}

	mu      sync.Mutex
	cfg     SystemConfig
	stopped bool
	err     error // why the rule may not hold
	// upstreams are as last told; readErr is why the last read failed.
	upstreams []netip.Addr
	readErr   error
	untold    bool // startsUntold
}

func setWindowsDNS(h windowsHost, c SystemConfig) (*windowsDNS, error) {
	if err := checkWindows(c); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &windowsDNS{host: h, stop: stop, done: make(chan struct{}), cfg: c, untold: startsUntold(c)}
	if err := s.apply(); err != nil && !errors.Is(err, errPolicyRules) {
		stop()
		return nil, errors.Join(err, h.removeRule())
	}
	// Before the first read, so a change during it is heard.
	changed, err := h.watch(ctx)
	if err != nil && c.Log != nil {
		c.Log.Warn("DNS: changes of the system's resolvers can't be watched; they are read again every so often", "every", windowsCheckEvery, "err", err)
	}
	if c.Upstreams != nil && !s.untold {
		s.upstreams, s.readErr = s.read()
	}
	go s.run(ctx, changed)
	return s, nil
}

func checkWindows(c SystemConfig) error {
	switch {
	case len(c.Servers) == 0:
		return errors.New("dns: no resolver address to point the system at")
	case !c.Supplemental:
		return nil
	}
	return checkSupplemental(c)
}

// apply writes the rule when it isn't there as wanted. mu held, or before run.
func (s *windowsDNS) apply() error {
	before := s.err
	s.err = func() error {
		want := nameRuleFor(s.cfg)
		if have, err := s.host.rule(); err != nil || !have.equal(want) {
			if err := s.host.writeRule(want); err != nil {
				return err
			}
		}
		policy, err := s.host.policyRules()
		if policy {
			return errPolicyRules
		}
		return err
	}()
	if s.err != nil && s.cfg.Log != nil && (before == nil || before.Error() != s.err.Error()) {
		s.cfg.Log.Warn("DNS: Windows may not ask the node", "err", s.err)
	}
	return s.err
}

func (s *windowsDNS) read() ([]netip.Addr, error) {
	adapters, err := s.host.adapters()
	return adapterUpstreams(adapters, s.cfg.Servers), err
}

func (s *windowsDNS) run(ctx context.Context, changed <-chan struct{}) {
	defer close(s.done)
	t := time.NewTicker(windowsCheckEvery)
	defer t.Stop()
	s.check() // the first read, when it is still owed
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case _, ok := <-changed:
			if !ok {
				changed = nil // the ticker goes on
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(windowsSettle):
			}
		}
		s.check()
	}
}

func (s *windowsDNS) check() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	_ = s.apply() // Problem says it
	tell := s.cfg.Upstreams
	if tell == nil {
		s.mu.Unlock()
		return
	}
	got, err := s.read()
	if err != nil {
		if s.readErr == nil && !s.untold && s.cfg.Log != nil {
			s.cfg.Log.Warn("DNS: reading the system's resolvers failed; keeping the previous upstreams", "err", err)
		}
		s.readErr = err
		s.mu.Unlock()
		return
	}
	changed := s.untold || !slices.Equal(got, s.upstreams)
	s.upstreams, s.readErr, s.untold = got, nil, false
	s.mu.Unlock()
	if changed {
		tell(got)
	}
}

func (s *windowsDNS) Update(c SystemConfig) error {
	if err := checkWindows(c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = c
	if err := s.apply(); !errors.Is(err, errPolicyRules) {
		return err
	}
	return nil // Problem says it: trying again wouldn't help
}

func (s *windowsDNS) Problem() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	switch {
	case s.err == nil:
	case s.cfg.Supplemental:
		errs = append(errs, fmt.Errorf("%w: %v", ErrNamesUnresolved, s.err))
	case errors.Is(s.err, errPolicyRules):
		errs = append(errs, unprotected(errPolicyRules.Error(), nil))
	default:
		errs = append(errs, unprotected("Windows' rule for names isn't in place", s.err))
	}
	if err := staleUpstreams(s.untold); err != nil {
		errs = append(errs, err)
	} else if s.readErr != nil {
		errs = append(errs, fmt.Errorf("%w: %v", ErrUpstreamsStale, s.readErr))
	}
	return errors.Join(errs...)
}

func (s *windowsDNS) Restore() error {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.stop()
	<-s.done
	return s.host.removeRule()
}
