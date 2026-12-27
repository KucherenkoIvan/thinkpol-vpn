package folder

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// MapFile is map.bin. Its callers take turns: Windows doesn't replace a file being read.
type MapFile struct {
	path string
	// last is what Changed read last.
	last os.FileInfo
}

func (f Folder) MapFile() *MapFile { return &MapFile{path: f.Map} }

func (m *MapFile) Path() string { return m.path }

func (m *MapFile) Read() ([]byte, error) {
	b, _, err := m.read()
	return b, err
}

// read checks the file and its directory as any other place's.
func (m *MapFile) read() ([]byte, os.FileInfo, error) {
	d, err := OpenDir(filepath.Dir(m.path))
	if err != nil {
		return nil, nil, fmt.Errorf("the map's directory: %w", err)
	}
	defer func() { _ = d.Close() }()
	return d.Read(filepath.Base(m.path), netmap.MaxEnvelopeSize)
}

// Changed is the file if it is another than Changed read last, or with forced, else nil. One
// that doesn't read counts as changed until it does.
func (m *MapFile) Changed(forced bool) ([]byte, error) {
	if !forced && m.last != nil {
		fi, err := os.Lstat(m.path)
		if err != nil {
			return nil, err
		}
		if os.SameFile(m.last, fi) && fi.Size() == m.last.Size() && fi.ModTime().Equal(m.last.ModTime()) {
			return nil, nil
		}
	}
	b, fi, err := m.read()
	if err == nil {
		m.last = fi
	}
	return b, err
}

// Write is for a map already there: the directory isn't made.
func (m *MapFile) Write(envelope []byte) error {
	d, err := OpenDir(filepath.Dir(m.path))
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Write(filepath.Base(m.path), envelope)
}
