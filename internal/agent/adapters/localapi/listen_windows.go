package localapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const pipeBuffer = 64 << 10

// Listen creates the pipe, which must not exist. go-winio hands over the rights
// with the first instance only: they are the pipe's, and every later instance is
// opened under them.
func Listen(path string, p Policy) (net.Listener, error) {
	var members []string
	if p.Members != nil {
		var err error
		if members, err = p.Members.Members(); err != nil {
			return nil, err
		}
	}
	l, err := winio.ListenPipe(path, &winio.PipeConfig{SecurityDescriptor: pipeSDDL(p.Group, members), InputBufferSize: pipeBuffer, OutputBufferSize: pipeBuffer})
	if err != nil {
		return nil, err
	}
	return newLimitListener(l, func() {}), nil
}

// dialSocket checks on every connection that an administrator or SYSTEM made the
// pipe. The server may learn who the client is, not act as it.
func dialSocket(ctx context.Context, path string) (net.Conn, error) {
	return dialPipe(ctx, path, pipeClientRights)
}

func dialPipe(ctx context.Context, path string, rights uint32) (net.Conn, error) {
	conn, err := winio.DialPipeAccessImpLevel(ctx, path, rights, winio.PipeImpLevelIdentification)
	if err != nil {
		return nil, err
	}
	if err := checkPipeOwner(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// AdmitMembers lets who is in the group now open the pipe of an agent that runs on;
// one that doesn't run reads the group when it starts. As an administrator.
func AdmitMembers(ctx context.Context, path, group string) error {
	id, err := findGroup(group)
	if err != nil {
		return err
	}
	members, err := winhost.GroupMembers(group)
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(pipeSDDL(id, members))
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	conn, err := dialPipe(ctx, path, pipeClientRights|windows.WRITE_DAC)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	h, err := pipeHandle(conn)
	if err != nil {
		return err
	}
	// The rights are the pipe's, whichever end of it they are set through.
	return winhost.Err("SetSecurityInfo", windows.SetSecurityInfo(h, windows.SE_KERNEL_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil))
}

func checkPipeOwner(conn net.Conn) error {
	h, err := pipeHandle(conn)
	if err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the pipe's owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("reading the pipe's owner: %w", err)
	}
	if owner.String() != sidAdministrators {
		return fmt.Errorf("the pipe is %s's, not the administrators': it isn't the thinkpol service's", owner)
	}
	return nil
}

func pipeHandle(conn net.Conn) (windows.Handle, error) {
	c, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("not a named pipe connection")
	}
	return windows.Handle(c.Fd()), nil
}

// callerOf reads the token the client had when it connected. Only before the first
// read: from then on a client that asked for dynamic tracking is whoever wrote the
// bytes last read, and until then it is no one.
func callerOf(conn net.Conn) (Caller, error) {
	h, err := pipeHandle(conn)
	if err != nil {
		return Caller{}, err
	}
	token, err := clientToken(h)
	if err != nil {
		return Caller{}, err
	}
	defer func() { _ = token.Close() }()
	user, err := token.GetTokenUser()
	if err != nil {
		return Caller{}, err
	}
	all, err := token.GetTokenGroups()
	if err != nil {
		return Caller{}, err
	}
	var groups []tokenGroup
	for _, g := range all.AllGroups() {
		groups = append(groups, tokenGroup{g.Sid.String(), g.Attributes})
	}
	return tokenCaller(user.User.Sid.String(), groups), nil
}

var procImpersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// clientToken impersonates on a goroutine of its own, so that if reverting fails
// its thread, left locked, ends with it and runs nothing else as the client.
func clientToken(pipe windows.Handle) (windows.Token, error) {
	// Loads both calls now: as the client, loading a DLL may fail, and
	// RevertToSelf then panics.
	if err := errors.Join(procImpersonateNamedPipeClient.Find(), windows.RevertToSelf()); err != nil {
		return 0, err
	}
	var token windows.Token
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		if ok, _, errno := procImpersonateNamedPipeClient.Call(uintptr(pipe)); ok == 0 {
			err = fmt.Errorf("impersonating the client: %w", errno)
			runtime.UnlockOSThread()
			return
		}
		// As the service itself: an Identification token may open nothing.
		err = windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token)
		if rerr := windows.RevertToSelf(); rerr == nil {
			runtime.UnlockOSThread()
		}
	}()
	<-done
	return token, err
}

// findGroup looks among this machine's own groups, never a domain's.
func findGroup(name string) (string, error) {
	host, err := windows.ComputerName()
	if err != nil {
		return "", err
	}
	sid, _, kind, err := windows.LookupSID("", host+`\`+name)
	if errors.Is(err, windows.ERROR_NONE_MAPPED) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if kind != windows.SidTypeAlias {
		return "", fmt.Errorf("%s is not a local group", sid)
	}
	return sid.String(), nil
}

// systemMembership is none: systemMembers says more.
func systemMembership() Membership { return nil }

// localGroup has the name: that is what Windows is asked by.
type localGroup string

func (g localGroup) Members() ([]string, error) { return winhost.GroupMembers(string(g)) }

func systemMembers(group string) Members { return localGroup(group) }
