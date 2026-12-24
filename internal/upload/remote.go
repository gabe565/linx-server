package upload

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"gabe565.com/linx-server/internal/config"
)

var errPrivateAddress = errors.New("remote address is not public")

//nolint:gochecknoglobals
var (
	publicTransport = newPublicTransport()

	globalIPv6 = netip.MustParsePrefix("2000::/3")

	// Special-purpose ranges that netip doesn't classify as private.
	// See https://www.iana.org/assignments/iana-ipv4-special-registry
	// and https://www.iana.org/assignments/iana-ipv6-special-registry.
	reservedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
	}
)

func remoteTransport() http.RoundTripper {
	if config.Default.RemoteUploadsAllowPrivate {
		return http.DefaultTransport
	}
	return publicTransport
}

// newPublicTransport returns a transport that only connects to public addresses.
// Addresses are checked after DNS resolution, so redirects and DNS rebinding are covered.
func newPublicTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			addr, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !isPublicAddr(addr.Addr()) {
				return fmt.Errorf("%w: %s", errPrivateAddress, addr.Addr())
			}
			return nil
		},
	}

	return &http.Transport{
		// A proxy would connect on our behalf and skip the address check.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Is6() && !globalIPv6.Contains(addr) {
		return false
	}
	return !slices.ContainsFunc(reservedPrefixes, func(p netip.Prefix) bool {
		return p.Contains(addr)
	})
}
