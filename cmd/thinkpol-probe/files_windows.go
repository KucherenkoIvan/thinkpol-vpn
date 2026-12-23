package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

func programDir() string { return knownFolder(windows.FOLDERID_ProgramFiles, probeName) }
func dataDir() string    { return knownFolder(windows.FOLDERID_ProgramData, probeName) }
func plainDir() string   { return dataDir() + "-plain" }

// knownFolder is Windows' own answer, not the environment's: this runs as
// administrator.
func knownFolder(id *windows.KNOWNFOLDERID, name string) string {
	dir, err := windows.KnownFolderPath(id, 0)
	if err != nil {
		panic(fmt.Sprintf("Windows doesn't say where its folders are: %v", err))
	}
	return filepath.Join(dir, name)
}

func checkFiles(r *report) {
	checkRunningImage(r)
	checkTrustedFolders(r)

	exe, err := os.Executable()
	var first, second []byte
	if err == nil {
		first, err = exec.Command(exe, "boot").Output()
	}
	if err == nil {
		second, err = exec.Command(exe, "boot").Output()
	}
	r.ask("Do two processes get the same name for this boot?", len(first) > 0 && string(first) == string(second), err, "")
}

// checkRunningImage is what an update does to a program that runs.
func checkRunningImage(r *report) {
	const (
		over  = "Does Windows refuse to rename a file over a running program?"
		aside = "Can a running program be renamed aside, and does it run on?"
		link  = "Can a running program be hard-linked?"
	)
	image, fresh := filepath.Join(programDir(), "image.exe"), filepath.Join(programDir(), "new.exe")
	err := errors.Join(copySelf(image), copySelf(fresh))
	var h *helper
	if err == nil {
		h, err = startHelper("echo", image)
	}
	if err != nil {
		for _, q := range []string{over, aside, link} {
			r.unknown(q, err)
		}
		return
	}
	defer func() { _ = h.cmd.Process.Kill(); _ = h.cmd.Wait() }()
	linkErr := os.Link(image, filepath.Join(programDir(), "link.exe"))
	r.answer(link, linkErr == nil, "%s", text(linkErr))
	overErr := os.Rename(fresh, image)
	r.answer(over, overErr != nil, "%s", text(overErr))
	if overErr == nil {
		r.unknown(aside, errors.New("not asked: the rename over it worked"))
		return
	}
	asideErr := errors.Join(os.Rename(image, filepath.Join(programDir(), "aside.exe")), os.Rename(fresh, image))
	_, err = h.in.Write([]byte("alive"))
	got := make([]byte, 5)
	if err == nil {
		_, err = io.ReadFull(h.out, got)
	}
	r.answer(aside, asideErr == nil && err == nil && string(got) == "alive", "%s; it answers %q %s", text(asideErr), got, text(err))
}

func copySelf(to string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o700)
}

func checkTrustedFolders(r *report) {
	err := func() error {
		dir, err := trusteddir.Make(filepath.Join(dataDir(), "state"))
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		for _, data := range []string{"one", "two"} { // the second replaces the first
			if err := trusteddir.WriteFile(dir, "file", []byte(data)); err != nil {
				return err
			}
			if got, err := trusteddir.ReadFile(dir, "file"); err != nil || string(got) != data {
				return fmt.Errorf("read %q back: %w", got, err)
			}
		}
		lock, err := trusteddir.Lock(dir, "lock")
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
		if again, err := trusteddir.Lock(dir, "lock"); !errors.Is(err, trusteddir.ErrLocked) {
			if err == nil {
				_ = again.Close()
			}
			return fmt.Errorf("a second lock wasn't refused as locked: %w", err)
		}
		return nil
	}()
	r.answer("Does thinkpol make, trust, write and lock a folder of its own under ProgramData?", err == nil, "%s; it is %s", text(err), ownership(dataDir()))

	err = os.Mkdir(plainDir(), 0o700)
	if err != nil {
		r.unknown("Does thinkpol refuse a folder made the usual way there?", err)
	} else {
		dir, err := trusteddir.Open(plainDir())
		if err == nil {
			_ = dir.Close()
		}
		r.answer("Does thinkpol refuse a folder made the usual way there?", err != nil, "%s; an administrator's own mkdir gives %s", text(err), ownership(plainDir()))
	}

	junction := filepath.Join(dataDir(), "junction")
	const links = "Does thinkpol refuse a junction to a folder it trusts?"
	if out, err := exec.Command(systemTool("cmd.exe"), "/c", "mklink", "/J", junction, filepath.Join(dataDir(), "state")).CombinedOutput(); err != nil {
		r.unknown(links, fmt.Errorf("making one: %w %s", err, out))
		return
	}
	dir, err := trusteddir.Open(junction)
	if err == nil {
		_ = dir.Close()
	}
	r.answer(links, err != nil, "%s", text(err))
}

func ownership(path string) string {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return text(err)
	}
	return sd.String()
}
