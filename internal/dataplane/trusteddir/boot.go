//go:build unix || windows

package trusteddir

import (
	"crypto/rand"
	"errors"
)

// bootKey is a registry key that is gone after a restart (Windows names no boot
// itself). Its rules are here, not beside the calls, so they are tested on every OS.
type bootKey interface {
	open() error              // makes it, volatile, if missing
	volatile() (bool, error)  // whether a restart removes it
	session() (string, error) // "" if it has none
	setSession(string) error
	remove() error
}

// sessionOf gives a key without a session a new one. A key that would outlive a
// restart, which only someone else can have made, is made anew: its session would
// pass another boot's records as this one's. A process killed before it named the
// session leaves none; two processes naming the first one at once can end up with
// one each, and the loser's records then count as another boot's.
func sessionOf(k bootKey) (string, error) {
	for range 2 {
		if err := k.open(); err != nil {
			return "", err
		}
		volatile, err := k.volatile()
		if err != nil {
			return "", err
		}
		if !volatile {
			if err := k.remove(); err != nil {
				return "", err
			}
			continue
		}
		s, err := k.session()
		if err != nil || s != "" {
			return s, err
		}
		if err := k.setSession(rand.Text()); err != nil {
			return "", err
		}
		return k.session()
	}
	return "", errors.New("a key a restart doesn't remove keeps coming back")
}
