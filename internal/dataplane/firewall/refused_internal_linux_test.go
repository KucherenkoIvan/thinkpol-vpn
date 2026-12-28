//go:build linux && !android

package firewall

import (
	"errors"
	"os"
	"testing"

	"github.com/google/nftables"
	"golang.org/x/sys/unix"
)

// RefuseBatches has the kernel refuse what is written until the test ends, as it does a
// rule it has no module for: it looks for the module, reads the batch again, and then
// answers with an acknowledgement too many before the error.
func RefuseBatches(t *testing.T) {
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

func TestManyOpenFilesAreAnError(t *testing.T) {
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.Fd() >= unix.FD_SETSIZE {
			break
		}
	}
	c, err := NFTConn(-1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListTables(); !errors.Is(err, unix.EMFILE) {
		t.Errorf("%v, want %v", err, unix.EMFILE)
	}
}
