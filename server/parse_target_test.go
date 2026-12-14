package server

import "testing"

func TestParseTarget(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		wantScheme string
		wantHost   string
		wantPort   int
		wantOK     bool
	}{
		{name: "explicit https URL", text: "test https://example.com/path?q=1", wantScheme: "https", wantHost: "example.com", wantPort: 443, wantOK: true},
		{name: "explicit URL wins over CIDR", text: "scan http://192.0.2.10:8080 in 192.0.2.0/24", wantScheme: "http", wantHost: "192.0.2.10", wantPort: 8080, wantOK: true},
		{name: "plain IP", text: "probe 192.0.2.10", wantScheme: "http", wantHost: "192.0.2.10", wantPort: 80, wantOK: true},
		{name: "IP port", text: "probe 192.0.2.10:8443", wantScheme: "https", wantHost: "192.0.2.10", wantPort: 8443, wantOK: true},
		{name: "domain", text: "probe Example.COM", wantScheme: "https", wantHost: "example.com", wantPort: 443, wantOK: true},
		{name: "domain port", text: "probe example.com:8080", wantScheme: "http", wantHost: "example.com", wantPort: 8080, wantOK: true},
		{name: "CIDR description does not seed scanner or gateway IP", text: "scan 192.168.31.0/24 from 192.168.31.20 through gateway 192.168.31.1", wantOK: false},
		// Target seed regression: prose punctuation must never enter the host,
		// and the explicit host:port target beats the port-less reference URL.
		{name: "parenthesized URL keeps no punctuation", text: "service on pentest-ground.com:6379 (https://pentest-ground.com). rebuilt often", wantScheme: "", wantHost: "pentest-ground.com", wantPort: 6379, wantOK: true},
		{name: "non-web port has no guessed scheme", text: "probe example.com:6379", wantScheme: "", wantHost: "example.com", wantPort: 6379, wantOK: true},
		{name: "explicit port beats bare URL", text: "target db.example.com:5432 documented at https://example.com", wantScheme: "", wantHost: "db.example.com", wantPort: 5432, wantOK: true},
		{name: "explicit port beats bare URL even after it", text: "see https://example.com then test db.example.com:5432", wantScheme: "", wantHost: "db.example.com", wantPort: 5432, wantOK: true},
		{name: "URL with explicit web port", text: "scan https://example.com:8443/app", wantScheme: "https", wantHost: "example.com", wantPort: 8443, wantOK: true},
		{name: "bare parenthesized URL still seeds", text: "docs at (https://example.com). end", wantScheme: "https", wantHost: "example.com", wantPort: 443, wantOK: true},
		{name: "URL trailing dot trimmed", text: "visit https://example.com. now", wantScheme: "https", wantHost: "example.com", wantPort: 443, wantOK: true},
		{name: "IP explicit non-web port", text: "probe 192.0.2.10:6379", wantScheme: "", wantHost: "192.0.2.10", wantPort: 6379, wantOK: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme, host, port, ok := parseTarget(tc.text)
			if ok != tc.wantOK || scheme != tc.wantScheme || host != tc.wantHost || port != tc.wantPort {
				t.Fatalf("parseTarget(%q)=(%q,%q,%d,%v), want (%q,%q,%d,%v)", tc.text, scheme, host, port, ok, tc.wantScheme, tc.wantHost, tc.wantPort, tc.wantOK)
			}
		})
	}
}
