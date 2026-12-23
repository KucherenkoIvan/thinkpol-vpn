//go:build !unix && !windows

package agent

func IsRoot() bool { return false }

const howToBeRoot = "run it as root"
