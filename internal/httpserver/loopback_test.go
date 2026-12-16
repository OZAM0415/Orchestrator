package httpserver

import "testing"

func TestLoopbackHost(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "127.1.2.3", "::1", "::ffff:127.0.0.1"} {
		if _, ok := LoopbackHost(host); !ok {
			t.Errorf("rejected %q", host)
		}
	}
	for _, host := range []string{"", "0.0.0.0", "::", "192.0.2.1", "127.0.0.1.example.org", "localhost.example.org", "127.1"} {
		if _, ok := LoopbackHost(host); ok {
			t.Errorf("accepted %q", host)
		}
	}
}
