package traefik_umami_plugin

import (
	"net"
	"net/http"
	"strings"
)

// Only analytics-related headers leave the application origin. Cookies,
// Authorization, Referer, forwarded URI and arbitrary credentials do not.
func copyAnalyticsHeaders(dst, src http.Header) {
	for _, name := range []string{"User-Agent", "Accept", "Accept-Language", "X-Umami-Cache"} {
		for _, value := range src.Values(name) {
			dst.Add(name, value)
		}
	}
}

// Use a forwarded address only when the operator explicitly trusts the proxy
// chain and Traefik is configured to discard untrusted forwarding headers.
func writeClientIP(dst http.Header, req *http.Request, config *Config) {
	ip, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		ip = req.RemoteAddr
	}
	if config.TrustForwardedFor && trustedProxy(ip, config.TrustedProxyCIDRs) {
		// Traverse from the connected peer towards the client, stopping at
		// the first untrusted hop. Never trust an arbitrary leftmost value.
		chain := strings.Split(strings.Join(req.Header.Values("X-Forwarded-For"), ","), ",")
		for i := len(chain) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(chain[i])
			if net.ParseIP(candidate) == nil {
				break
			}
			ip = candidate
			if !trustedProxy(ip, config.TrustedProxyCIDRs) {
				break
			}
		}
	}
	if net.ParseIP(ip) != nil {
		dst.Set("X-Forwarded-For", ip)
		dst.Set("X-Umami-Client-IP", ip)
	}
}

func trustedProxy(ip string, cidrs []string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	for _, cidr := range cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil && network.Contains(parsed) {
			return true
		}
	}
	return false
}
