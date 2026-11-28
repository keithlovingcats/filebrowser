package relay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

// maxRedirects caps redirect hops; each hop is re-validated (todo.md 11.2).
const maxRedirects = 10

// NewClient builds the HTTP client used for every upstream fetch. SSRF
// protection (todo.md section 11, item 2) works in two layers:
//
//   - ValidateURL rejects non-http(s) schemes, embedded credentials and
//     hostless URLs before a request is even built, and CheckRedirect repeats
//     it on every hop (and drops the user's custom headers on a cross-host hop).
//   - The dialer's Control hook checks the concrete IP at connect time, which
//     is the authoritative check and defeats DNS rebinding (a hostname that
//     resolves public first and private later never gets connected).
//
// The client has no overall Timeout because parts are multi-gigabyte; bounded
// phases use the transport's header/handshake timeouts and the request context.
// Proxies from the environment are deliberately ignored so a proxy hop cannot
// bypass the per-IP check.
func NewClient() *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	dialer.Control = func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("invalid dial address %q", address)
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("could not parse dial address %q", address)
		}
		return checkPublicIP(ip)
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr, CheckRedirect: checkRedirect}
}

// ValidateURL enforces the URL shape: http or https only, with a host. The
// address policy itself is enforced once, at connect time, by the dialer (see
// NewClient); resolving host names here would be both redundant and unsafe
// under DNS rebinding, so it is deliberately not done.
func ValidateURL(_ context.Context, u *url.URL) error {
	if u == nil || u.String() == "" {
		return errors.New("链接为空")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("只允许 http 和 https 链接，收到 %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return errors.New("链接缺少主机名")
	}
	if u.User != nil {
		return errors.New("链接不能包含用户名或密码，请改用自定义 Header")
	}
	return nil
}

// checkPublicIP rejects loopback, private, link-local, unspecified, multicast
// and carrier-grade NAT addresses. The error is a *blockedAddressError so the
// download loop never retries it.
func checkPublicIP(ip net.IP) error {
	blocked := func() error {
		return &blockedAddressError{fmt.Errorf("地址 %s 不允许访问", ip)}
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	switch {
	case ip.IsUnspecified(), ip.IsLoopback(), ip.IsPrivate(),
		ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsMulticast(), ip.IsInterfaceLocalMulticast():
		return blocked()
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8 "this network"
			return blocked()
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 CGNAT
			return blocked()
		case v4[0] == 255: // 255.255.255.255 and the reserved class E block
			return blocked()
		}
	}
	return nil
}

// checkRedirect re-validates every redirect target before it is followed, and
// keeps the user's custom headers (which may carry API keys or tokens) from
// following a redirect to another host: net/http only strips Authorization and
// Cookie for it.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("重定向超过 %d 次", maxRedirects)
	}
	if err := ValidateURL(req.Context(), req.URL); err != nil {
		return err
	}
	if len(via) > 0 && req.URL.Host != via[0].URL.Host {
		for name := range via[0].Header {
			if !relayOwnedHeader(name) {
				req.Header.Del(name)
			}
		}
	}
	return nil
}

// relayOwnedHeader reports whether name is set by the relay itself for every
// hop rather than supplied by the user.
func relayOwnedHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Range", "Accept-Encoding", "User-Agent":
		return true
	}
	return false
}
