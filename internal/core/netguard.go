package core

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Outbound requests to addresses that people (not the operator) type into
// Hollr go through a guarded dialer. The check runs on the IP actually being
// dialled, after DNS resolution, so a hostname that resolves (or later
// re-resolves) to an internal address is refused too.

// ErrBlockedAddress is returned when a destination isn't allowed.
var ErrBlockedAddress = errors.New("destination address is not allowed")

// Never reachable from user-configured URLs, whatever the settings:
// cloud metadata and other link-local services, unspecified, multicast,
// broadcast and reserved space, and IPv6 forms that embed an IPv4 address.
var alwaysBlocked = prefixes(
	"0.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
	"192.88.99.0/24", "198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
	"::/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16",
	"fe80::/10", "fec0::/10", "ff00::/8",
)

// Internal networks: refused for callbacks and webhooks unless the operator
// allows private URLs; allowed for AI providers and MCP servers, which are
// often a local model or a sidecar.
var internalNets = prefixes(
	"10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	"::1/128", "fc00::/7",
)

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func inAny(ip netip.Addr, ps []netip.Prefix) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// AddrAllowed reports whether ip may be dialled. allowInternal admits
// loopback, private and CGNAT space; link-local, metadata and the other
// always-blocked ranges are refused regardless.
func AddrAllowed(ip netip.Addr, allowInternal bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || inAny(ip, alwaysBlocked) {
		return false
	}
	if inAny(ip, internalNets) {
		return allowInternal
	}
	return ip.IsGlobalUnicast()
}

func guardedDialer(allowInternal bool) *net.Dialer {
	return &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return ErrBlockedAddress
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !AddrAllowed(ip, allowInternal) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, host)
			}
			return nil
		},
	}
}

func guardedTransport(allowInternal, useProxy bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = guardedDialer(allowInternal).DialContext
	if !useProxy {
		// A proxy would resolve and dial the destination itself, out of
		// reach of the check above.
		t.Proxy = nil
	}
	return t
}

// newHTTPClients builds the three outbound clients:
//
//   - infra: AI providers, MCP servers and channel APIs. Loopback and LAN
//     are fine (Ollama, sidecars); metadata and link-local never are.
//   - outbound: API-channel callbacks, outgoing webhooks and AI actions.
//     Public addresses only (unless allowPrivate), no redirects.
//   - media: attachment downloads named in channel payloads. Same address
//     rules as outbound; a few redirects are followed because CDNs use them,
//     and every hop is dialled through the same guard.
func newHTTPClients(allowPrivate bool) (infra, outbound, media *http.Client) {
	infra = &http.Client{Timeout: 45 * time.Second, Transport: guardedTransport(true, true)}
	strict := guardedTransport(allowPrivate, false)
	outbound = &http.Client{Timeout: 30 * time.Second, Transport: strict,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	media = &http.Client{Timeout: 60 * time.Second, Transport: strict,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" && !allowPrivate {
				return errors.New("redirect to a non-https address")
			}
			return nil
		}}
	return
}

// CheckOutboundURL validates an address someone typed for Hollr to call
// (an API callback, webhook or AI action) before it's saved. The dial-time
// guard is the real protection; this catches mistakes early with a clear
// message and rejects forms the guard can't see (credentials, templated hosts).
func (a *App) CheckOutboundURL(raw, label string) error {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.Contains(u.Host, "{{") {
		if err == nil && strings.Contains(u.Host, "{{") {
			return Invalid("%s can't use placeholders in the domain. Put them in the path or query instead.", label)
		}
		return Invalid("%s must be a full address, like https://example.com/hook", label)
	}
	if u.User != nil {
		return Invalid("%s can't include a username or password. Use a header or the signing secret instead.", label)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !a.Cfg.AllowPrivateURLs {
			return Invalid("%s must use https://", label)
		}
	default:
		return Invalid("%s must use https://", label)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		if !AddrAllowed(ip, a.Cfg.AllowPrivateURLs) {
			return Invalid("%s points to a private or internal address, which Hollr won't call", label)
		}
	} else if !a.Cfg.AllowPrivateURLs && (host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") || !strings.Contains(host, ".")) {
		return Invalid("%s points to a private or internal address, which Hollr won't call", label)
	}
	return nil
}

// blockedErr turns a guard refusal into a permanent delivery failure, so
// the job queue doesn't keep retrying an address that will never be allowed.
func blockedErr(err error) error {
	if errors.Is(err, ErrBlockedAddress) {
		return PermanentError{"Hollr won't send to a private or internal address"}
	}
	return err
}
