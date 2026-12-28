//go:build linux && !android

package supervisor

import (
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/google/nftables"
	"golang.org/x/sys/unix"
)

// refuseBatches is package firewall's RefuseBatches.
func refuseBatches(t *testing.T) {
	t.Cleanup(func() { flush = (*nftables.Conn).Flush })
	flush = func(c *nftables.Conn) error {
		table := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: "refused"})
		c.AddChain(&nftables.Chain{Name: "refused", Table: table, Type: "tp-no-such-type",
			Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter})
		return c.Flush()
	}
}

func TestTablesTheKernelRefusesAreAnError(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	for name, write := range map[string]func() error{
		"isolation":         func() error { return buildIsolation(goldenState()) },
		"isolation removed": removeIsolation,
		"leftovers removed": func() error {
			tables, err := isolationTables()
			if err == nil && len(tables) == 0 {
				err = errors.New("nothing to remove")
			}
			return errors.Join(err, removeTables(tables))
		},
		"container's": func() error { return buildContainerTable(containerState{uid: DefaultUIDBase}) },
		"space's": func() error {
			ns, err := os.Open("/proc/thread-self/ns/net")
			if err != nil {
				return err
			}
			defer func() { _ = ns.Close() }()
			return applySpaceTable(ns, transitOf(DefaultTransitIPv4, DefaultTransitIPv6, 0), spaceEgress{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			node, err := os.Open("/proc/thread-self/ns/net")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = node.Close() }()
			runtime.LockOSThread()
			if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := unix.Setns(int(node.Fd()), unix.CLONE_NEWNET); err == nil {
					runtime.UnlockOSThread()
				}
			}()
			if err := errors.Join(buildIsolation(goldenState()), write(), buildIsolation(goldenState())); err != nil {
				t.Fatal(err)
			}
			refuseBatches(t)
			if err := write(); err == nil {
				t.Error("no error")
			}
		})
	}
}
