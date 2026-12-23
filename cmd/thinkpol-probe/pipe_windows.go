package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Only administrators can make a pipe under this prefix, so nobody else can take the
// name while the service is down.
const pipeName = `\\.\pipe\ProtectedPrefix\Administrators\` + probeName

// clientAccess is what a member's client needs and no more: read and write data,
// read attributes and the descriptor, synchronize. Generic write would let it make
// instances of the pipe.
const clientAccess = 0x120083

// pipeSDDL is what thinkpol's own pipe has (package localapi), with INTERACTIVE for
// its group.
var pipeSDDL = fmt.Sprintf("O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;%#x;;;IU)", clientAccess)

// servePipe tells every client who the pipe says it is, twice: before anything was
// read from it, when thinkpol asks (package localapi), and after. Windows' own
// documentation says only the second works.
func servePipe() (net.Listener, string, error) {
	l, err := winio.ListenPipe(pipeName, &winio.PipeConfig{SecurityDescriptor: pipeSDDL})
	if err != nil {
		return nil, "", fmt.Errorf("listening on the pipe: %w", err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				before := pipeClient(c)
				if _, err := c.Read(make([]byte, 1)); err == nil {
					_, _ = fmt.Fprintf(c, "%s\n%s\n", before, pipeClient(c))
				}
			}()
		}
	}()
	sd, err := windows.SecurityDescriptorFromString(pipeSDDL)
	if err != nil {
		return nil, "", errors.Join(err, l.Close())
	}
	return l, sd.String(), nil // as Windows words it, to compare with what a client sees
}

var impersonatePipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// pipeClient is "<SID> administrator=<bool>", or "nobody: <why>".
func pipeClient(c net.Conn) string {
	runtime.LockOSThread()
	if ok, _, err := impersonatePipeClient.Call(c.(interface{ Fd() uintptr }).Fd()); ok == 0 {
		runtime.UnlockOSThread()
		return "nobody: " + text(err)
	}
	var token windows.Token
	err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token)
	if windows.RevertToSelf() == nil {
		runtime.UnlockOSThread() // else the thread, still the client's, ends with this goroutine
	}
	if err != nil {
		return "nobody: " + text(err)
	}
	defer func() { _ = token.Close() }()
	who, err := describeToken(token)
	if err != nil {
		return "nobody: " + text(err)
	}
	return who
}

func describeToken(t windows.Token) (string, error) {
	user, err := t.GetTokenUser()
	if err != nil {
		return "", err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return "", err
	}
	member, err := t.IsMember(admins)
	return fmt.Sprintf("%s administrator=%v", user.User.Sid, member), err
}

// seenAs is who the server takes a client for, before and after it read from it.
type seenAs struct{ before, after string }

// dialPipe connects and asks who the server takes this thread for.
func dialPipe(level winio.PipeImpLevel) (c net.Conn, who seenAs, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err = winio.DialPipeAccessImpLevel(ctx, pipeName, clientAccess, level)
	if err != nil {
		return nil, who, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Write([]byte{'?'})
	in := bufio.NewReader(c)
	for _, line := range []*string{&who.before, &who.after} {
		if err == nil {
			*line, err = in.ReadString('\n')
			*line = strings.TrimSpace(*line)
		}
	}
	if err != nil {
		_ = c.Close()
		return nil, who, err
	}
	return c, who, nil
}

func pipeDescriptor(c net.Conn) (string, error) {
	sd, err := windows.GetSecurityInfo(windows.Handle(c.(interface{ Fd() uintptr }).Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	return sd.String(), nil
}

func checkPipe(r *report) {
	const (
		second = "Does a pipe's second connection carry the owner and the access list the first was made with?"
		caller = "Does the pipe tell who the caller is?"
		early  = "Does it tell before the caller has said anything, which is when thinkpol asks?"
	)
	l, want, err := servePipe()
	if err != nil {
		r.unknown("Can this program make a pipe under the administrators' prefix?", err)
		return
	}
	defer func() { _ = l.Close() }()
	var got [2]string
	var who seenAs
	for i := range got { // both stay open: the second is another instance
		var c net.Conn
		if c, who, err = dialPipe(winio.PipeImpLevelIdentification); err != nil {
			break
		}
		defer func() { _ = c.Close() }()
		if got[i], err = pipeDescriptor(c); err != nil {
			break
		}
	}
	r.ask(second, got[0] == got[1] && got[1] == want, err, "asked for %s, first %s, second %s", want, got[0], got[1])
	self, err2 := windows.GetCurrentProcessToken().GetTokenUser()
	if err2 == nil {
		want := self.User.Sid.String() + " administrator=true"
		r.ask(caller, who.after == want, err, "%s", who.after)
		r.ask(early, who.before == want, err, "%s", who.before)
	}
	c, who, err := dialPipe(winio.PipeImpLevelAnonymous)
	if err == nil {
		_ = c.Close()
	}
	hidden := strings.HasPrefix(who.before, "nobody") && strings.HasPrefix(who.after, "nobody")
	r.answer("Is a caller who hides their identity nobody?", err != nil || hidden, "%s; %s; %s", who.before, who.after, text(err))
}

func checkPipeAsSystem(r *report) {
	r.ask("Did the service answer?", true, asSystem(r, "pipe"), "")
	r.ask("Did the service answer for the signed-in user?", true, asSystem(r, "pipe-user"), "")
}

// checkPipeAsUser runs as SYSTEM, which can take the signed-in user's ordinary token,
// the one their programs have, onto a thread.
func checkPipeAsUser(r *report) {
	const (
		squat    = "Is an ordinary program kept from making a pipe under the administrators' prefix?"
		instance = "Is an ordinary program kept from adding an instance to our pipe?"
		client   = "Can an ordinary program connect, and is it seen as its user and not an administrator?"
	)
	l, _, err := servePipe()
	if err == nil {
		defer func() { _ = l.Close() }()
		err = asSignedInUser(func(user windows.Token) error {
			self, err := describeToken(user)
			if err != nil {
				return err
			}
			err = makePipe(pipeName + "-squat")
			r.answer(squat, errors.Is(err, windows.ERROR_ACCESS_DENIED), "%s", text(err))
			err = makePipe(pipeName)
			r.answer(instance, errors.Is(err, windows.ERROR_ACCESS_DENIED), "%s", text(err))
			c, who, err := dialPipe(winio.PipeImpLevelIdentification)
			if err == nil {
				_ = c.Close()
			}
			r.answer(client, err == nil && who.after == self && strings.HasSuffix(self, "administrator=false"), "the user is %s, seen as %s, before it said anything as %s, elevated %v; %s", self, who.after, who.before, user.IsElevated(), text(err))
			return nil
		})
	}
	if err != nil {
		for _, q := range []string{squat, instance, client} {
			r.unknown(q, err)
		}
	}
}

func makePipe(name string) error {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.CreateNamedPipe(p, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, nil)
	if err != nil {
		return err
	}
	return windows.CloseHandle(h)
}

func asSignedInUser(f func(windows.Token) error) error {
	session, err := activeSession()
	if err != nil {
		return err
	}
	var primary, token windows.Token
	if err := windows.WTSQueryUserToken(session, &primary); err != nil {
		return fmt.Errorf("the signed-in user's token: %w", err)
	}
	defer func() { _ = primary.Close() }()
	if err := windows.DuplicateTokenEx(primary, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &token); err != nil {
		return err
	}
	defer func() { _ = token.Close() }()
	runtime.LockOSThread() // for good: this process ends right after
	if err := windows.SetThreadToken(nil, token); err != nil {
		return err
	}
	return errors.Join(f(token), windows.RevertToSelf())
}

func activeSession() (uint32, error) {
	var list *windows.WTS_SESSION_INFO
	var n uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &list, &n); err != nil {
		return 0, err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	for _, s := range unsafe.Slice(list, n) {
		if s.State == windows.WTSActive {
			return s.SessionID, nil
		}
	}
	return 0, errors.New("nobody is signed in")
}
