package httpserver

import (
	"net"
	"strings"
)

// LoopbackHost pins localhost to IPv4 so plaintext credentials never depend on DNS.
func LoopbackHost(host string) (string, bool) {
	if strings.EqualFold(host, "localhost") {
		return "127.0.0.1", true
	}
	return host, net.ParseIP(host).IsLoopback()
}
