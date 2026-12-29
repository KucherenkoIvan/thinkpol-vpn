package firewall

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

// sitesPassed are the real addresses that the kill switch, while there is one, lets root's TCP
// and UDP to: a table of its anchor that changes without the rest being loaded again.
type sitesPassed struct {
	mu    sync.Mutex
	addrs []netip.Prefix
	pf    pfctl // nil while this process has loaded no kill switch
}

// passedSites is of all this process's kill switches.
var passedSites sitesPassed

// PassSites replaces the direct sites' addresses that the kill switch lets this process's
// connections to, which is in place on return, and in every kill switch after it.
func PassSites(ctx context.Context, real []netip.Addr) error { return passedSites.set(ctx, real) }

func (s *sitesPassed) set(ctx context.Context, real []netip.Addr) error {
	addrs := make([]netip.Prefix, len(real))
	var text strings.Builder
	for i, a := range real {
		addrs[i] = netip.PrefixFrom(a, a.BitLen())
		text.WriteString(a.String() + "\n")
	}
	addrs = sortedPrefixes(addrs)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pf != nil && !slices.Equal(addrs, s.addrs) {
		if _, err := s.pf.run(ctx, []byte(text.String()), "-a", KillSwitchAnchor, "-t", killSwitchSites, "-T", "replace", "-f", "-"); err != nil {
			return fmt.Errorf("firewall: let direct sites past the kill switch: %w", err)
		}
	}
	s.addrs = addrs
	return nil
}
