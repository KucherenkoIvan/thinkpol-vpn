package firewall

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// tokenRecord is written as soon as `pfctl -E` returns, and removed once the
// reference is released.
const tokenRecord = "pf-guard.token"

const tokenHeader = "# thinkpol firewall: the pf enable reference (pfctl -E) the IPv6 guard holds; released with pfctl -X"

// pfToken is a pf enable reference: pid is the `pfctl -E` that took it. A zero
// value is a token not known yet.
type pfToken struct {
	value uint64
	pid   int
}

type tokenStore struct {
	dir  string
	boot func() (string, error)
	// record and header are the guard's when empty.
	record, header string
}

func (s tokenStore) name() string {
	if s.record == "" {
		return tokenRecord
	}
	return s.record
}

func (s tokenStore) head() string {
	if s.header == "" {
		return tokenHeader
	}
	return s.header
}

type recordState int

const (
	recordNone recordState = iota
	recordHeld
	recordStale // it holds nothing that can be released
)

func (s tokenStore) read() (pfToken, recordState, error) {
	d, err := trusteddir.Make(s.dir)
	if err != nil {
		return pfToken{}, recordNone, err
	}
	defer func() { _ = d.Close() }()
	t, state, _, err := s.readIn(d)
	return t, state, err
}

// peek is read without making the record's directory.
func (s tokenStore) peek() (pfToken, recordState, staleWhy, error) {
	d, err := trusteddir.Open(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return pfToken{}, recordNone, "", nil
	}
	if err != nil {
		return pfToken{}, recordNone, "", err
	}
	defer func() { _ = d.Close() }()
	return s.readIn(d)
}

// staleWhy is fixed text, never the record's content (it may hold a token).
type staleWhy string

const (
	staleOtherBoot  staleWhy = "written in another boot session"
	staleNotRegular staleWhy = "not a regular file"
	staleNoBoot     staleWhy = "no boot line before its body"
	staleBody       staleWhy = "a body that isn't one token line"
)

func (s tokenStore) readIn(d *os.File) (pfToken, recordState, staleWhy, error) {
	boot, err := s.boot()
	if err != nil {
		return pfToken{}, recordNone, "", err
	}
	body, err := trusteddir.ReadRecord(d, s.name(), boot)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return pfToken{}, recordNone, "", nil
	case errors.Is(err, unix.ELOOP), errors.Is(err, trusteddir.ErrNotRegular):
		return pfToken{}, recordStale, staleNotRegular, nil
	case errors.Is(err, trusteddir.ErrOtherBoot):
		return pfToken{}, recordStale, staleOtherBoot, nil
	case errors.Is(err, trusteddir.ErrNoBoot):
		return pfToken{}, recordStale, staleNoBoot, nil
	case err != nil:
		return pfToken{}, recordNone, "", err
	}
	t, ok := parseTokenRecord(body)
	if !ok {
		return pfToken{}, recordStale, staleBody, nil
	}
	return t, recordHeld, "", nil
}

// parseTokenRecord reads "token <value|unknown> pid <pid>".
func parseTokenRecord(body []byte) (pfToken, bool) {
	var t pfToken
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || l[0] == '#' {
			continue
		}
		f := strings.Fields(l)
		if n > 0 || len(f) != 4 || f[0] != "token" || f[2] != "pid" {
			return pfToken{}, false
		}
		var v uint64
		var err1 error
		if f[1] != "unknown" {
			if v, err1 = strconv.ParseUint(f[1], 10, 64); v == 0 {
				err1 = errors.New("zero")
			}
		}
		pid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil || pid <= 0 {
			return pfToken{}, false
		}
		t = pfToken{value: v, pid: pid}
		n++
	}
	return t, n == 1 && sc.Err() == nil
}

func (s tokenStore) write(t pfToken) error {
	boot, err := s.boot()
	if err != nil {
		return err
	}
	d, err := trusteddir.Make(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	value := "unknown"
	if t.value != 0 {
		value = strconv.FormatUint(t.value, 10)
	}
	body := fmt.Sprintf("token %s pid %d\n", value, t.pid)
	if err := trusteddir.WriteRecord(d, s.name(), s.head(), boot, []byte(body)); err != nil {
		return fmt.Errorf("firewall: %w", err)
	}
	return nil
}

func (s tokenStore) remove() error {
	d, err := trusteddir.Make(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return trusteddir.Remove(d, s.name())
}
