package netmap

import (
	"errors"
	"fmt"
)

// RFC 1035's limit.
const maxLabel = 63

func checkName(name string, maxLen int, dashLast bool) bool {
	if name == "" || len(name) > maxLen || name[0] == '-' || !dashLast && name[len(name)-1] == '-' {
		return false
	}
	for _, c := range name {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// Zones returns the DNS zones that a space's nodes have their names in, by the space's name:
// the node laptop of the space home is laptop.home.tpol.internal, and also
// laptop.home.thinkpol.internal. The first zone is the one to show. The top-level domain
// internal is reserved for private use, so no name on the internet is hidden.
func Zones(space string) []string {
	return []string{space + ".tpol.internal", space + ".thinkpol.internal"}
}

// CheckLabel returns an error if name can't be a node's or a space's: 1 to 63 lowercase letters,
// digits and dashes, beginning and ending with a letter or digit.
func CheckLabel(name string) error {
	if checkName(name, maxLabel, false) {
		return nil
	}
	return fmt.Errorf("name %q: use 1-%d lowercase letters, digits and dashes, starting and ending with a letter or digit", name, maxLabel)
}

// validateNames is Build's check. Readers don't check names: the resolver
// ignores one it can't serve.
func (s *Section) validateNames() error {
	named := s.SpaceName != "" || s.Node.Name != ""
	for _, p := range s.Peers {
		named = named || p.Name != ""
	}
	if !named {
		return nil
	}
	if !s.Node.LANOrTunnel() {
		return errors.New("names: only for nodes with LAN or tunnel on")
	}
	if s.SpaceName == "" {
		return errors.New("names: no space name for them")
	}
	if err := CheckLabel(s.SpaceName); err != nil {
		return fmt.Errorf("space %w", err)
	}
	taken := make(map[string]bool, len(s.Peers)+1)
	check := func(name string) error {
		if name == "" {
			return nil
		}
		if err := CheckLabel(name); err != nil {
			return err
		}
		if taken[name] {
			return fmt.Errorf("name %q taken twice", name)
		}
		taken[name] = true
		return nil
	}
	if err := check(s.Node.Name); err != nil {
		return fmt.Errorf("node %w", err)
	}
	for _, p := range s.Peers {
		if err := check(p.Name); err != nil {
			return fmt.Errorf("peer %v: %w", p.ID, err)
		}
	}
	return nil
}
