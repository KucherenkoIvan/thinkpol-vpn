//go:build linux && !android

package supervisor

import (
	"os"
	"testing"

	"github.com/google/nftables"
)

// refuseBatches is package firewall's RefuseBatches.
func refuseBatches(t *testing.T) {
	open := nftConn
	t.Cleanup(func() { nftConn = open })
	nftConn = func(netns int) (*nftables.Conn, error) {
		c, err := open(netns)
		if err == nil {
			table := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: "refused"})
			c.AddChain(&nftables.Chain{Name: "refused", Table: table, Type: "tp-no-such-type",
				Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter})
		}
		return c, err
	}
}

func TestTablesTheKernelRefusesAreAnError(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	ns, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer ns.Close()
	if err := buildIsolation(goldenState()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeIsolation() })
	tables, err := isolationTables()
	if err != nil || len(tables) != 2 {
		t.Fatalf("%d tables, %v", len(tables), err)
	}
	refuseBatches(t)
	for name, write := range map[string]func() error{
		"isolation":         func() error { return buildIsolation(goldenState()) },
		"isolation removed": removeIsolation,
		"leftovers removed": func() error { return removeTables(tables) },
		"container's":       func() error { return buildContainerTable(containerState{uid: DefaultUIDBase}) },
		"space's": func() error {
			return applySpaceTable(ns, transitOf(DefaultTransitIPv4, DefaultTransitIPv6, 0), spaceEgress{})
		},
	} {
		if err := write(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
