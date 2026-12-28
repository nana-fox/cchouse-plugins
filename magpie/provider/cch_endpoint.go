package provider

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var cchDNSLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var cchPathLabel = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
var cchNumber = regexp.MustCompile(`^(0x[0-9a-f]+|[0-9]+)$`)

// Accept exactly the base the user confirmed. Never silently fix a URL,
// pick a scheme, strip an API suffix or interpret a key as a query.
func cchEndpoint(base string) bool {
	if len(base) > 2048 || !strings.HasPrefix(base, "https://") || strings.ContainsAny(base, "?#%\\") {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.User != nil || u.Host == "" || u.RawPath != "" || u.String() != base {
		return false
	}
	h := u.Hostname()
	host := h
	if ip, err := netip.ParseAddr(h); err == nil {
		if ip.String() != h || ip.Is4In6() {
			return false
		}
		if ip.Is6() {
			host = "[" + h + "]"
		}
	} else {
		labels := strings.Split(h, ".")
		if len(h) > 253 || cchNumber.MatchString(labels[len(labels)-1]) {
			return false
		}
		for _, label := range labels {
			if !cchDNSLabel.MatchString(label) {
				return false
			}
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || n == 443 || strconv.Itoa(n) != port {
			return false
		}
		host += ":" + port
	}
	if host != u.Host || anthropicBase(base) != base {
		return false
	}
	if u.Path != "" {
		for _, s := range strings.Split(strings.TrimPrefix(u.Path, "/"), "/") {
			if s == "." || s == ".." || !cchPathLabel.MatchString(s) {
				return false
			}
		}
	}
	return true
}
