//go:build unix || windows

package trusteddir

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrLocked     = errors.New("locked by another process")
	ErrNotRegular = errors.New("not a regular file")
)

var ErrOtherBoot = errors.New("written in another boot session")

// ErrNoBoot: the record has no boot line before its body, so WriteRecord didn't
// write it.
var ErrNoBoot = errors.New("no boot session")

// WriteRecord writes header, one comment line ('#'), then "boot <boot>", then
// body, as WriteFile does.
func WriteRecord(dir *os.File, name, header, boot string, body []byte) error {
	path := filepath.Join(dir.Name(), name)
	if !strings.HasPrefix(header, "#") || strings.Contains(header, "\n") {
		return fmt.Errorf("%s: header %q is not one comment line", path, header)
	}
	if f := strings.Fields(boot); len(f) != 1 || f[0] != boot {
		return fmt.Errorf("%s: boot session %q is not one field", path, boot)
	}
	data := append([]byte(header+"\nboot "+boot+"\n"), body...)
	return WriteFile(dir, name, data)
}

// ReadRecord returns what follows the record's boot line. Its errors never quote
// the record's content: a record may hold what must not leave it (the pf guard's
// token), and its errors reach logs and diagnostics.
func ReadRecord(dir *os.File, name, boot string) ([]byte, error) {
	data, err := ReadFile(dir, name)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir.Name(), name)
	n := 0
	for rest := data; len(rest) > 0; {
		line, next, _ := bytes.Cut(rest, []byte("\n"))
		rest = next
		n++
		l := strings.TrimSpace(string(line))
		if l == "" || l[0] == '#' {
			continue
		}
		f := strings.Fields(l)
		if f[0] != "boot" {
			return nil, fmt.Errorf("%s: line %d, before the boot session, is no boot line: %w", path, n, ErrNoBoot)
		}
		if len(f) == 1 {
			return nil, fmt.Errorf("%s: a boot line without a session: %w", path, ErrNoBoot)
		}
		if strings.Join(f[1:], " ") != boot {
			return nil, fmt.Errorf("%s: %w", path, ErrOtherBoot)
		}
		return rest, nil
	}
	return nil, fmt.Errorf("%s: %w", path, ErrNoBoot)
}
