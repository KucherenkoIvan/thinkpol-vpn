package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// RunByManager runs the agent as the service and reports true, or reports false in a
// process Windows' service manager didn't start. The agent's stderr is the crash
// trace at tracePath, the Go runtime's included; without that file, nothing.
func RunByManager(tracePath string, agent func(context.Context, *os.File) int) (bool, error) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		return false, err
	}
	if f, err := os.OpenFile(tracePath, os.O_WRONLY|os.O_CREATE, 0o600); err == nil {
		// Not O_APPEND: it takes the right to cut the file.
		_, _ = f.Seek(0, io.SeekEnd)
		if err := windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd())); err != nil {
			return true, err
		}
		os.Stderr = f
	}
	// Without its console: through it Windows also tells a service of every user who
	// signs out, which Go takes for a SIGTERM.
	_, _, _ = windows.NewLazySystemDLL("kernel32.dll").NewProc("FreeConsole").Call()
	return true, svc.Run(ServiceName, handler(func(ctx context.Context) int {
		// Who was taken out of the group since the last start may start it no more.
		if err := hostSCM().refreshRights(ctx, runTool); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "the right to start the service stays as it was:", err)
		}
		return agent(ctx, os.Stderr)
	}))
}

type handler func(context.Context) int

// Execute ends a run Windows is to restart by ending the process unannounced: that
// is always a failure to it, where a stop with an error code counts only once the
// machine has restarted since `sc failureflag` said so.
func (agent handler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	controls := make(chan uint32)
	go func() {
		for r := range requests {
			controls <- uint32(r.Cmd)
		}
	}()
	const limit = StopTimeoutSeconds * time.Second
	stopping := func() { status <- svc.Status{State: svc.StopPending, WaitHint: uint32(limit.Milliseconds())} }
	code, again := supervise(controls, stopping, limit, agent)
	if again {
		os.Exit(max(code, 1))
	}
	return false, 0
}
