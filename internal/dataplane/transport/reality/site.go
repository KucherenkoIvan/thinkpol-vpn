package reality

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"time"
)

// CheckSite is what Listen checks of a target, for a site that is picked before there is
// a listener. target is the address it answered at, for the map. Its error is a few
// words for whoever picks.
func CheckSite(ctx context.Context, site string) (target netip.AddrPort, away time.Duration, err error) {
	if _, err := netip.ParseAddr(site); err == nil {
		return target, 0, errors.New("not a site's name")
	}
	lctx, cancel := context.WithTimeout(ctx, detectWait)
	defer cancel()
	// By its name first, which finds an address that this machine reaches.
	conn, err := new(net.Dialer).DialContext(lctx, "tcp", net.JoinHostPort(site, "443"))
	if errors.As(err, new(*net.DNSError)) {
		return target, 0, errors.New("no such site")
	}
	if err == nil {
		target = conn.RemoteAddr().(*net.TCPAddr).AddrPort()
		_ = conn.Close()
		began := time.Now()
		conn, err = new(net.Dialer).DialContext(lctx, "tcp", target.String())
		away = time.Since(began)
	}
	if err != nil {
		return target, 0, errors.New("no answer")
	}
	_ = conn.Close()
	return target, away, fits(ctx, target, site, nil)
}

func fits(ctx context.Context, target netip.AddrPort, site string, roots *x509.CertPool) error {
	if err := readSystemRoots(ctx); err != nil {
		return err
	}
	names := map[string]bool{site: true}
	switch err := verifyTarget(ctx, target.String(), names, roots, detectWait, nil); {
	case errors.Is(err, errNoTLS13):
		return errors.New("no TLS 1.3")
	case errors.As(err, new(x509.HostnameError)), errors.As(err, new(x509.UnknownAuthorityError)), errors.As(err, new(x509.CertificateInvalidError)):
		return errors.New("its certificate doesn't verify")
	case err != nil:
		return errors.New("no answer over TLS")
	}
	if detect(ctx, upstreamRecords{}, target.String(), names, detectWait) != nil {
		return errors.New("its TLS can't be imitated")
	}
	return nil
}
