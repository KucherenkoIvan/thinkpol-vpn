//go:build linux && !android

package firewall

import (
	"fmt"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

const (
	usersTable = "thinkpol-programs"
	usersSet   = "users"
)

// PassUsers lets what users send for UsersPassFor, and nobody else's packets by it,
// around the kill switch and the IPv6 guard, with one table in the calling thread's
// network namespace that replaces the one before; without users it's removed:
//
//	table inet thinkpol-programs {
//	  set users { type uid; flags timeout; timeout 30s; elements = <users> }
//	  chain output { type filter hook output priority -150; policy accept;
//	    meta skuid @users meta mark set <routetable.Mark>
//	  }
//	}
//
// The kill switch and the guard, which come last, let that mark out. It isn't what
// routes the packets: routetable.Want.Users does. A thinkpol that is killed leaves the
// table, and no user in it 30 seconds later.
func PassUsers(users []uint32) error {
	c, err := nftConn(-1)
	if err != nil {
		return err
	}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: usersTable}
	c.AddTable(table)
	c.DelTable(table)
	if len(users) > 0 {
		c.AddTable(table)
		set := &nftables.Set{Table: table, Name: usersSet, KeyType: nftables.TypeUID, HasTimeout: true, Timeout: UsersPassFor}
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
		c.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: []expr.Any{
			&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
			&expr.Lookup{SourceRegister: 1, SetName: set.Name, SetID: set.ID},
			&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(routetable.Mark)},
			&expr.Meta{Key: expr.MetaKeyMARK, Register: 1, SourceRegister: true},
		}})
	}
	if err := c.Flush(); err != nil {
		return fmt.Errorf("firewall: let the programs' users out: %w", err)
	}
	return nil
}
