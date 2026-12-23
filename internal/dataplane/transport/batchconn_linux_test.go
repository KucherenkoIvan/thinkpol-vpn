package transport_test

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// The kernel refuses to split what it may not put a checksum on.
func TestARunTheKernelRefusesGoesOneByOne(t *testing.T) {
	server, _ := openBatchConn(t, "127.0.0.1:0")
	client, c := openBatchConn(t, "127.0.0.1:0")
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var optErr error
	if err := raw.Control(func(fd uintptr) { optErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_NO_CHECK, 1) }); err != nil || optErr != nil {
		t.Fatal(err, optErr)
	}
	ds := batch(1000, 1000, 1000, 500, 1200, 1200)
	if err := client.WriteBatch(ds, server.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	expectDatagrams(t, server, client.LocalAddr(), ds...)
}

func TestTheLargestDatagramArrivesWhole(t *testing.T) {
	server, _ := openBatchConn(t, "127.0.0.1:0")
	client, _ := openBatchConn(t, "127.0.0.1:0")
	ds := batch(65507, 65507, 10)
	if err := client.WriteBatch(ds, server.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	expectDatagrams(t, server, client.LocalAddr(), ds...)
}

// What waits is read together: one read takes a run whole.
func TestWaitingDatagramsAreReadTogether(t *testing.T) {
	server, _ := openBatchConn(t, "127.0.0.1:0")
	client, _ := openBatchConn(t, "127.0.0.1:0")
	if err := client.WriteBatch(batch(same(40, 1200)...), server.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	ds, err := server.ReadBatch()
	if err != nil || len(ds) != 40 {
		t.Fatalf("read %d together, %v; want 40", len(ds), err)
	}
}

func TestABurstWaitsForABusyReader(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab") // CAP_NET_ADMIN, to go past the system's limit
	}
	if lost := sendUnread(t, 600); lost != 0 {
		t.Errorf("%d of 600 datagrams were lost", lost)
	}
}

func TestTheSocketCountsWhatTheKernelDrops(t *testing.T) {
	if lost := sendUnread(t, 5000); lost == 0 {
		t.Error("5000 datagrams fit in the socket's buffer: nothing was dropped")
	}
}

// sendUnread sends n full-size datagrams before the first is read, reads those that
// arrived, and returns the rest, which the socket must have counted as dropped.
func sendUnread(t *testing.T, n int) uint64 {
	t.Helper()
	server, _ := openBatchConn(t, "127.0.0.1:0")
	client, _ := openBatchConn(t, "127.0.0.1:0")
	for range n {
		if err := client.WriteBatch(batch(1460), server.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	dropped := server.(interface{ Dropped() uint64 }).Dropped()
	readDatagrams(t, server, n-int(dropped))
	return dropped
}
