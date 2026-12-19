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
	if config.TrustForwardedFor {
		first := strings.TrimSpace(strings.Split(req.Header.Get("X-Forwarded-For"), ",")[0])
		if net.ParseIP(first) != nil {
			ip = first
		}
	}
	if net.ParseIP(ip) != nil {
		dst.Set("X-Forwarded-For", ip)
		dst.Set("X-Umami-Client-IP", ip)
	}
}
