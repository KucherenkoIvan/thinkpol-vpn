//go:build unix && !darwin

package localapi

func systemGroup(string) string { return "" }

// systemMembership is none: the recorded groups are the ones the file system uses
// too.
func systemMembership() Membership { return nil }
