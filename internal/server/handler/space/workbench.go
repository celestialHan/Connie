package space

import (
	"context"
	"net"
	"net/http"
	"strings"
)

type workbenchListenerKey struct{}

// WorkbenchListenerContext records the bound listener address before net/http
// supplies the per-connection address, which can be loopback on a wildcard listener.
func WorkbenchListenerContext(ctx context.Context, addr net.Addr) context.Context {
	tcp, ok := addr.(*net.TCPAddr)
	return context.WithValue(ctx, workbenchListenerKey{}, ok &&
		(tcp.IP.Equal(net.IPv4(127, 0, 0, 1)) || tcp.IP.Equal(net.IPv6loopback)))
}

func IsLoopbackWorkbench(r *http.Request) bool {
	loopback, _ := r.Context().Value(workbenchListenerKey{}).(bool)
	return loopback && loopbackWorkbenchHost(r.Host)
}

func loopbackWorkbenchHost(authority string) bool {
	host, _, err := net.SplitHostPort(authority)
	if err != nil {
		host = authority
		if authority == "[::1]" {
			return true
		}
	}
	return host == "127.0.0.1" || strings.EqualFold(host, "localhost") || host == "::1" && err == nil
}

func WorkbenchOriginAllowed(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	for _, site := range r.Header.Values("Sec-Fetch-Site") {
		for _, value := range strings.Split(site, ",") {
			if strings.EqualFold(strings.TrimSpace(value), "cross-site") {
				return false
			}
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return len(origins) == 1 && loopbackWorkbenchHost(r.Host) && origins[0] == scheme+"://"+r.Host
}
