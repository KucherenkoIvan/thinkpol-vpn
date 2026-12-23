package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// cleanUp removes everything any command of the probe can have left, whenever it
// was ended. Nothing it looks for is an error if missing.
func cleanUp() error {
	return undoAll([]step{
		{"firewall", removeFirewall},
		{"DNS rule", removeNameRule},
		{"service " + dependentService, func() error { return removeService(dependentService) }},
		{"service " + mainService, func() error { return removeService(mainService) }},
		{"boot session's registry key", removeBootSession},
		{"folder " + dataDir(), func() error { return removeFolder(dataDir()) }},
		{"folder " + plainDir(), func() error { return removeFolder(plainDir()) }},
		{"folder " + programDir(), func() error { return removeFolder(programDir()) }},
	})
}

// removeFolder waits for a program in it to end: Windows keeps a running one.
func removeFolder(path string) error {
	var err error
	if waitErr := waitFor(10*time.Second, "it to be free", func() (bool, error) {
		err = os.RemoveAll(path)
		return err == nil, nil
	}); waitErr != nil {
		return errors.Join(waitErr, err)
	}
	return nil
}

// removeBootSession leaves the key to a thinkpol that is installed: it is the same one.
func removeBootSession() error {
	for _, dir := range []*windows.KNOWNFOLDERID{windows.FOLDERID_ProgramFiles, windows.FOLDERID_ProgramData} {
		if _, err := os.Stat(knownFolder(dir, "thinkpol")); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	const parent = `SOFTWARE\thinkpol`
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, parent+`\Boot`); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, parent, registry.READ)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := k.Stat()
	_ = k.Close()
	if err != nil || info.SubKeyCount+info.ValueCount > 0 {
		return err
	}
	return registry.DeleteKey(registry.LOCAL_MACHINE, parent)
}

const markFile = "mark"

// mark leaves one of each thing whose life across "Shut down" is asked, for after to
// look for.
func mark(ctx context.Context) error {
	return addToReport(func(r *report) error {
		if err := cleanUp(); err != nil {
			return err
		}
		exe, err := install(r)
		if err == nil {
			err = child(ctx, r.w, exe, "check", "mark")
		}
		if err != nil {
			return errors.Join(err, cleanUp())
		}
		fmt.Printf("Now choose Start, Power, Shut down (not Restart). Switch the machine on again, then:\n\n    %s after\n\nIf you change your mind: %s cleanup\n", exeName, exeName)
		return nil
	})
}

func after(ctx context.Context) error {
	exe := filepath.Join(programDir(), exeName)
	if _, err := os.Stat(exe); err != nil {
		return fmt.Errorf("run \"%s mark\" and shut down first: %w", exeName, err)
	}
	return addToReport(func(r *report) error {
		r.printf("\n== After \"Shut down\" and power on\n")
		err := child(ctx, r.w, exe, "check", "after")
		if err != nil {
			r.unknown("What is missing above", err)
		}
		left := cleanUp()
		r.answer("Is everything the probe added gone again?", left == nil, "%s", text(left))
		return errors.Join(err, left)
	})
}

func addToReport(f func(*report) error) error {
	path, err := reportPath()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	if err := f(&report{out}); err != nil {
		return err
	}
	fmt.Printf("\nThe report is %s. Don't post it anywhere public.\n", path)
	return nil
}

func plantMark(r *report) {
	err := func() error {
		fw, err := openFirewall()
		if err != nil {
			return err
		}
		if err := fw.add(fw.outlives, filter{slot: slotA, block: true, program: true, to: addrs(docA)}); err != nil {
			return err
		}
		m, err := mgr.Connect()
		if err != nil {
			return err
		}
		defer func() { _ = m.Disconnect() }()
		s, err := makeService(m, mainService, nil, "idle")
		if err != nil {
			return err
		}
		defer func() { _ = s.Close() }()
		if err := s.Start(); err != nil {
			return err
		}
		if err := waitFor(10*time.Second, "the service to start", func() (bool, error) { return starts() == 1, nil }); err != nil {
			return err
		}
		st, err := s.Query()
		if err != nil {
			return err
		}
		boot, err := trusteddir.BootSession()
		if err != nil {
			return err
		}
		dir, err := trusteddir.Open(programDir())
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		return trusteddir.WriteRecord(dir, markFile, "# "+probeName, boot, []byte(strconv.Itoa(int(st.ProcessId))))
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, text(err))
		os.Exit(1)
	}
	r.printf("\nMarked at %s.\n", time.Now().Format(time.DateTime))
}

func checkAfter(r *report) {
	kind, err := powershell("$e = Get-WinEvent -MaxEvents 1 -FilterHashtable @{LogName='System'; ProviderName='Microsoft-Windows-Kernel-Boot'; Id=27}; \"$($e.TimeCreated.ToString('s')) type $($e.Properties[0].Value)\"")
	r.ask("Was the last start a Fast Startup?", strings.HasSuffix(strings.TrimSpace(kind), "type 1"), err, "%s (0 full, 1 Fast Startup, 2 from hibernation)", kind)

	ok, seen, err := expect(addrs(docB), addrs(docA))
	r.ask("Did a static filter live through it?", ok, err, "%s", seen)

	pid, err := func() (string, error) {
		boot, err := trusteddir.BootSession()
		if err != nil {
			return "", err
		}
		dir, err := trusteddir.Open(programDir())
		if err != nil {
			return "", err
		}
		defer func() { _ = dir.Close() }()
		b, err := trusteddir.ReadRecord(dir, markFile, boot)
		return string(b), err
	}()
	r.answer("Is it still the same boot session?", err == nil, "%s", text(err))
	all, err := services()
	now := strconv.Itoa(int(all[mainService].ProcessId))
	r.ask("Did a running service live through it?", all[mainService].CurrentState == windows.SERVICE_RUNNING && starts() == 1, err, "process %s, marked %s, %s", now, pid, logged())
}
