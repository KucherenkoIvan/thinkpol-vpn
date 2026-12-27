//go:build !linux || android

package program

import (
	"errors"
	"os/exec"
)

// Supported is an error where a program can't be confined.
func Supported() error {
	return errors.New("a transport as a program of its own needs Linux")
}

func (p *Program) checkFile() error { return p.unconfined() }
func (p *Program) killUser() error  { return p.unconfined() }

func (p *Program) as(_ uint32, f func() error) error { return f() }
func (p *Program) command() *exec.Cmd                { return exec.Command(p.Path) }

func (p *Program) unconfined() error {
	if p.UID == 0 {
		return nil
	}
	return Supported()
}
