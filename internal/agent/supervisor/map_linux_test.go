//go:build linux && !android

package supervisor

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// What isn't one regular file of a map's size, or doesn't check, ends the worker;
// a map that does is passed on whole.
func TestAWorkersMapIsReadAsAStrangers(t *testing.T) {
	envelope := bytes.Repeat([]byte("a map "), 50_000)
	sealed := func(t *testing.T) *os.File {
		f, err := ipc.SealedFile("test-map", envelope)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for name, tc := range map[string]struct {
		files  func(t *testing.T) []*os.File
		refuse bool
		taken  bool
	}{
		"a map":             {files: func(t *testing.T) []*os.File { return []*os.File{sealed(t)} }, taken: true},
		"one that's no map": {files: func(t *testing.T) []*os.File { return []*os.File{sealed(t)} }, refuse: true},
		"no file":           {files: func(*testing.T) []*os.File { return nil }},
		"two files":         {files: func(t *testing.T) []*os.File { return []*os.File{sealed(t), sealed(t)} }},
		"a pipe nobody writes": {files: func(t *testing.T) []*os.File {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.Close() })
			return []*os.File{r}
		}},
		"an empty file": {files: func(t *testing.T) []*os.File { return []*os.File{sized(t, 0)} }},
		"a file over the limit, all hole": {files: func(t *testing.T) []*os.File {
			return []*os.File{sized(t, ipc.MaxFileSize+1)}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ends, child, err := ipc.NewPair()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ends.Control.Close(); _ = ends.Data.Close() }()
			w, err := ipc.FromFile(child[0])
			for _, f := range child {
				_ = f.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			ready, gone := make(chan error, 1), make(chan error, 1)
			var got []byte
			go readControl(ends.Control, ready, gone, nil, nil, func(b []byte) error {
				got = b
				if tc.refuse {
					return errors.New("not a map")
				}
				return nil
			}, nil, nil)
			files := tc.files(t)
			for _, m := range []ipc.Message{{Kind: ipc.KindReady}, {Kind: ipc.KindMap, Files: files}} {
				if err := w.Send(m); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range files {
				_ = f.Close()
			}
			if err := <-ready; err != nil {
				t.Fatal(err)
			}
			if tc.taken {
				// It goes on reading: the worker's own end is what stops it.
				_ = w.Close()
			}
			err = <-gone
			_ = w.Close()
			if tc.taken != errors.Is(err, io.EOF) {
				t.Errorf("the worker ended with %v", err)
			}
			if want := tc.taken || tc.refuse; want != bytes.Equal(got, envelope) || !want && got != nil {
				t.Errorf("passed on %d bytes", len(got))
			}
		})
	}
}

func sized(t *testing.T, size int64) *os.File {
	f, err := os.CreateTemp(t.TempDir(), "map")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return f
}

// A worker that keeps something new all the time costs one write a second, and its
// last is written when it ends.
func TestWhatAWorkerKeepsIsWrittenRarely(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var written []string
		sn := &session{
			sup: &Supervisor{opts: Options{Keep: func(_ netmap.SpaceID, b []byte) { written = append(written, string(b)) }}},
			w:   &worker{}, p: &process{gone: make(chan struct{})}, kept: make(chan []byte, 1),
		}
		ended := make(chan struct{})
		go func() { defer close(ended); sn.keep() }()
		for i := range 100 {
			sn.takeKept([]byte(strconv.Itoa(i)))
			bubble.Pass(100 * time.Millisecond)
		}
		if len(written) < 10 || len(written) > 11 || written[0] != "0" { // in 10 seconds
			t.Errorf("written: %v", written)
		}
		sn.takeKept([]byte("the last"))
		close(sn.p.gone)
		<-ended
		if last := written[len(written)-1]; last != "the last" {
			t.Errorf("the last written is %q", last)
		}
	})
}
