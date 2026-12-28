//go:build linux && !android

package firewall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
)

const (
	usersTable = "thinkpol-programs"
	usersSet   = "users"
)

// PassUsers lets what users send for DirectTimeout, and nobody else's packets by it,
// around the kill switch and the IPv6 guard, and confines confined to its reach, with one
// table in the calling thread's network namespace that replaces the one before; without either it's
// removed:
//
//	table inet thinkpol-programs {
//	  set users { type uid; flags timeout; timeout 30s; elements = <users> }
//	  chain output { type filter hook output priority -150; policy accept;
//	    meta skuid @users meta mark set <routetable.Mark>
//	    meta skuid <confined> oifname <TUN> drop
//	    per site: meta skuid <confined> daddr A meta l4proto tcp th dport P meta mark set <routetable.Mark>
//	  }
//	  chain confined { as AddReach has it }
//	  chain input { type filter hook input priority filter; policy accept;
//	    per listener: iifname <TUN> daddr A meta l4proto <udp or tcp> th dport P drop
//	  }
//	}
//
// The kill switch and the guard, which come last, let that mark out. It isn't what
// routes the packets: routetable.Want.Users does. A thinkpol that is killed leaves the
// table, and no user in the set 30 seconds later; confined has no process then.
func PassUsers(users []uint32, confined *Confined) error {
	if len(users) > 0 || confined != nil && confined.AroundTunnel {
		if err := checkReversePath("/proc"); err != nil {
			return err
		}
	}
	c, err := nftConn(-1)
	if err != nil {
		return err
	}
	if err := new(KillSwitch).probe(c); err != nil {
		if len(users) == 0 && confined == nil && errors.Is(err, ErrKillSwitchUnsupported) {
			return nil // no table to remove
		}
		return err
	}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: usersTable}
	c.AddTable(table)
	c.DelTable(table)
	if len(users) > 0 || confined != nil {
		c.AddTable(table)
		set := &nftables.Set{Table: table, Name: usersSet, KeyType: nftables.TypeUID, HasTimeout: true, Timeout: DirectTimeout}
		var elements []nftables.SetElement
		for _, u := range users {
			elements = append(elements, nftables.SetElement{Key: binaryutil.NativeEndian.PutUint32(u)})
		}
		if err := c.AddSet(set, elements); err != nil {
			return fmt.Errorf("firewall: the programs' users: %w", err)
		}
		accept := nftables.ChainPolicyAccept
		chain := c.AddChain(&nftables.Chain{Name: outputChain, Table: table, Type: nftables.ChainTypeFilter,
			Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityMangle, Policy: &accept})
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: append([]expr.Any{
			&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
			&expr.Lookup{SourceRegister: 1, SetName: set.Name, SetID: set.ID},
		}, setMark()...)})
		if confined != nil {
			addConfined(c, table, chain, confined)
		}
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("firewall: let the programs' users out: %w", err)
	}
	if confined == nil {
		return nil
	}
	// Flush doesn't tell of what the kernel has no module for: it takes one acknowledgement
	// for each message, and a kernel that looked for a module sends more, the error last.
	chains, err := c.ListChainsOfTableFamily(nftables.TableFamilyINet)
	if err != nil {
		return fmt.Errorf("firewall: read the programs' users back: %w", err)
	}
	if !slices.ContainsFunc(chains, func(ch *nftables.Chain) bool { return ch.Table.Name == usersTable && ch.Name == confinedChain }) {
		return errors.New("firewall: the kernel refused the rules for who listens: it may lack nft_ct")
	}
	return nil
}

// checkReversePath is an error where a strict rp_filter on the way out drops the
// programs' replies: the kernel looks for the way back without the user, and finds the
// tunnel.
func checkReversePath(proc string) error {
	filter := func(where string) string {
		b, _ := os.ReadFile(filepath.Join(proc, "sys/net/ipv4/conf", where, "rp_filter"))
		return strings.TrimSpace(string(b))
	}
	routes, err := os.ReadFile(filepath.Join(proc, "net/route")) // the main table's
	if err != nil {
		return fmt.Errorf("firewall: %w", err)
	}
	all := filter("all")
	for line := range strings.Lines(string(routes)) {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != "00000000" {
			continue
		}
		// The kernel takes the greater of the two.
		if own := filter(f[0]); max(all, own) == "1" {
			return fmt.Errorf("firewall: rp_filter drops what answers a transport's program or this node's listeners on %s: run sysctl -w net.ipv4.conf.all.rp_filter=2", f[0])
		}
	}
	return nil
}
