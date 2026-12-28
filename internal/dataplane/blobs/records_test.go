package blobs

import (
	"bytes"
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs/blobstest"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// record is one that no other n's is taken for.
func record(n, size int) []byte {
	b := bytes.Repeat([]byte{7}, size)
	binary.BigEndian.PutUint32(b, uint32(n))
	return b
}

func newsServer(t *testing.T, tn *blobstest.Net, m *netmap.Map) node {
	t.Helper()
	s := startNode(t, tn, 1, nil, fast)
	p := s.plan(nil)
	p.Map = m
	s.Update(p)
	bubble.Pass(100 * time.Millisecond)
	return s
}

// heardRecords are the records that came since the last call.
func (w *watcher) heardRecords(d time.Duration) (out []int) {
	bubble.Pass(d)
	for _, n := range w.news {
		for _, r := range n.Records {
			out = append(out, int(binary.BigEndian.Uint32(r)))
		}
	}
	w.news = nil
	return out
}

func wantRecords(t *testing.T, what string, got []int, want ...int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: records %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: records %v, want %v", what, got, want)
		}
	}
}

// Each record comes once, in order, whatever became of the question, the asker or the
// server meanwhile.
func TestAServersRecordsComeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		m := newMapSpace(t).build(t, 7)
		server := newsServer(t, tn, m)
		w := watchServer(t, tn, 2)
		wantRecords(t, "none yet", w.heardRecords(5*time.Second))
		server.KeepRecord(record(1, 256))
		wantRecords(t, "the first", w.heardRecords(5*time.Second), 1)
		server.KeepRecord(record(2, 512))
		server.KeepRecord(record(3, 256))
		wantRecords(t, "two together", w.heardRecords(5*time.Second), 2, 3)
		w.AskAgain()
		wantRecords(t, "asked anew", w.heardRecords(time.Hour))

		// Away for some minutes.
		here := w.Service.plan
		w.Update(Plan{})
		bubble.Pass(time.Minute)
		server.KeepRecord(record(4, 256))
		bubble.Pass(5 * time.Minute)
		server.KeepRecord(record(5, 256))
		wantRecords(t, "away", w.heardRecords(time.Minute))
		w.Update(here)
		wantRecords(t, "back", w.heardRecords(time.Minute), 4, 5)

		// One that asks for the first time gets all that is left.
		wantRecords(t, "another asker", watchServer(t, tn, 3).heardRecords(5*time.Second), 4, 5)
	})
}

func TestARestartedServersRecordsComeOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		m := newMapSpace(t).build(t, 7)
		w := watchServer(t, tn, 2)
		server := newsServer(t, tn, m)
		server.KeepRecord(record(1, 256))
		w.AskAgain()
		wantRecords(t, "before", w.heardRecords(time.Minute), 1)
		server.stop()
		wantRecords(t, "gone", w.heardRecords(time.Minute))
		server = newsServer(t, tn, m)
		server.KeepRecord(record(2, 256))
		server.KeepRecord(record(3, 256))
		w.AskAgain()
		wantRecords(t, "restarted", w.heardRecords(time.Minute), 2, 3)
		server.KeepRecord(record(4, 256))
		wantRecords(t, "after", w.heardRecords(time.Minute), 4)
	})
}

func TestAServerKeepsFewRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		server := newsServer(t, tn, newMapSpace(t).build(t, 7))
		for i := range 1000 {
			server.KeepRecord(record(i, 1024))
		}
		got := watchServer(t, tn, 2).heardRecords(5 * time.Second)
		if len(got) == 0 || len(got) > maxKept/1024 || got[len(got)-1] != 999 || got[0] != 1000-len(got) {
			t.Errorf("of many: %v, want the newest that fit in %d bytes", got, maxKept)
		}
		// Those too old go, but the newest is how things are now.
		bubble.Pass(keptFor)
		server.KeepRecord(record(1000, 1024))
		wantRecords(t, "after a while", watchServer(t, tn, 3).heardRecords(5*time.Second), 1000)
		bubble.Pass(24 * time.Hour)
		wantRecords(t, "after a day", watchServer(t, tn, 4).heardRecords(5*time.Second), 1000)
		if n := len(server.records.kept); n != 1 {
			t.Errorf("%d records are held", n)
		}
	})
}

// Somebody who looks is told every 10 s, and one who doesn't gets nothing of it.
func TestSomebodyWhoLooksIsToldEveryTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := blobstest.New()
		server := newsServer(t, tn, newMapSpace(t).build(t, 7))
		server.KeepRecord(record(1, 256))
		w, other := watchServerNow(t, tn, 2, true), watchServer(t, tn, 3)
		bubble.Pass(time.Minute + time.Second)
		if n := len(w.news); n < 6 || n > 8 {
			t.Errorf("told %d times in a minute", n)
		}
		for _, n := range w.news {
			if string(n.Now) != "now" {
				t.Errorf("told %q", n.Now)
			}
		}
		wantRecords(t, "the record", w.heardRecords(0), 1)
		if len(other.news) != 1 || other.news[0].Now != nil {
			t.Errorf("who doesn't look heard %v", other.news)
		}
	})
}
