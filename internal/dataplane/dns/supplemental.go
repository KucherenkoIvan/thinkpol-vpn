//go:build darwin || windows || (linux && !android)

package dns

import "errors"

// A resolver with no match domain would take every name.
func checkSupplemental(c SystemConfig) error {
	if c.Supplemental && len(c.Search) == 0 {
		return errors.New("dns: a supplemental resolver needs the domains it answers for")
	}
	return nil
}
