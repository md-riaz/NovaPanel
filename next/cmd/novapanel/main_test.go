package main

import "testing"

func TestDashboardListensOnLoopbackOnly(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8183", "[::1]:8183"} {
		if err := localAddress(address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, address := range []string{"0.0.0.0:8183", "[::]:8183", ":8183", "0.0.0.0", "example.com:8183"} {
		if err := localAddress(address); err == nil {
			t.Errorf("accepted %s", address)
		}
	}
}

func TestDashboardRequiresHTTPSOutsideLoopback(t *testing.T) {
	for _, origin := range []string{"https://panel.example", "http://localhost:8183", "http://[::1]:8183"} {
		if err := dashboardURL(origin); err != nil {
			t.Errorf("%s: %v", origin, err)
		}
	}
	for _, origin := range []string{"http://panel.example", "https://panel.example/path", "http://owner@localhost", "file:///etc/config"} {
		if err := dashboardURL(origin); err == nil {
			t.Errorf("accepted %s", origin)
		}
	}
}
