package dnsbench

import (
	"net/netip"
	"testing"
)

// mustParseServers parses a list in which every entry is expected to be valid.
func mustParseServers(t *testing.T, raw string) []Server {
	t.Helper()
	servers, invalid := ParseServers(raw)
	if len(invalid) != 0 {
		t.Fatalf("ParseServers(%q) rejected %q", raw, invalid)
	}
	return servers
}

func TestParseServers(t *testing.T) {
	got := mustParseServers(t, " 1.1.1.1 , udp://8.8.8.8, tls://dns.google , https://cloudflare-dns.com/dns-query , h3://dns.alidns.com/dns-query ,, 1.1.1.1 ")
	want := []Server{
		{Name: "1.1.1.1 (UDP)", Address: "1.1.1.1", Protocol: UDP},
		{Name: "8.8.8.8 (UDP)", Address: "8.8.8.8", Protocol: UDP},
		{Name: "dns.google (DoT)", Address: "dns.google", Protocol: DOT},
		{Name: "cloudflare-dns.com (DoH)", Address: "https://cloudflare-dns.com/dns-query", Protocol: DOH},
		{Name: "dns.alidns.com (DoH3)", Address: "https://dns.alidns.com/dns-query", Protocol: DOH3},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d servers %v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("server %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseServersEmpty(t *testing.T) {
	got, invalid := ParseServers("  , , ")
	if len(got) != 0 || len(invalid) != 0 {
		t.Fatalf("expected nothing, got servers %v, invalid %v", got, invalid)
	}
}

func TestParseServersIPv6(t *testing.T) {
	got := mustParseServers(t,
		"2606:4700:4700::1111, udp://[2001:4860:4860::8888], [2620:fe::fe]",
	)

	want := []Server{
		{
			Name:     "2606:4700:4700::1111 (UDP)",
			Address:  "2606:4700:4700::1111",
			Protocol: UDP,
		},
		{
			Name:     "2001:4860:4860::8888 (UDP)",
			Address:  "2001:4860:4860::8888",
			Protocol: UDP,
		},
		{
			Name:     "2620:fe::fe (UDP)",
			Address:  "2620:fe::fe",
			Protocol: UDP,
		},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d servers %v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("server %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDefaultServersIncludeIPv6(t *testing.T) {
	want := []Server{
		{Name: "AliDNS 1 (UDP/IPv6)", Address: "2400:3200::1", Protocol: UDP},
		{Name: "AliDNS 2 (UDP/IPv6)", Address: "2400:3200:baba::1", Protocol: UDP},
		{Name: "Google 1 (UDP/IPv6)", Address: "2001:4860:4860::8888", Protocol: UDP},
		{Name: "Google 2 (UDP/IPv6)", Address: "2001:4860:4860::8844", Protocol: UDP},
		{Name: "Cloudflare 1 (UDP/IPv6)", Address: "2606:4700:4700::1111", Protocol: UDP},
		{Name: "Cloudflare 2 (UDP/IPv6)", Address: "2606:4700:4700::1001", Protocol: UDP},
		{Name: "Quad9 1 (UDP/IPv6)", Address: "2620:fe::fe", Protocol: UDP},
		{Name: "Quad9 2 (UDP/IPv6)", Address: "2620:fe::9", Protocol: UDP},
	}

	byName := make(map[string]Server, len(DefaultServers))
	for _, server := range DefaultServers {
		byName[server.Name] = server
	}

	for _, expected := range want {
		got, ok := byName[expected.Name]
		if !ok {
			t.Errorf("missing default IPv6 server %q", expected.Name)
			continue
		}
		if got != expected {
			t.Errorf("server %q = %+v, want %+v", expected.Name, got, expected)
		}
	}
}

// The built-in list is filtered down to the reachable address families, while
// hostname-based servers survive either way because they can resolve to both.
func TestDefaultServersForNetwork(t *testing.T) {
	const hostname = "https://dns.google/dns-query"

	tests := []struct {
		name         string
		capabilities NetworkCapabilities
		excluded     func(netip.Addr) bool // literal addresses that must be gone
		mustKeep     []string
		wantFullList bool
	}{
		{
			name:         "IPv4-only drops IPv6 literals",
			capabilities: NetworkCapabilities{IPv4: true},
			excluded:     netip.Addr.Is6,
			mustKeep:     []string{"1.1.1.1", hostname},
		},
		{
			name:         "IPv6-only drops IPv4 literals",
			capabilities: NetworkCapabilities{IPv6: true},
			excluded:     netip.Addr.Is4,
			mustKeep:     []string{"2606:4700:4700::1111", hostname},
		},
		{
			name:         "dual stack keeps everything",
			capabilities: NetworkCapabilities{IPv4: true, IPv6: true},
			mustKeep:     []string{"1.1.1.1", "2606:4700:4700::1111", hostname},
			wantFullList: true,
		},
		{
			// A probe that detects neither family is likelier to be wrong than
			// to describe a host that truly reaches nothing, so nothing is cut.
			name:         "no detected family keeps everything",
			capabilities: NetworkCapabilities{},
			mustKeep:     []string{"1.1.1.1", "2606:4700:4700::1111", hostname},
			wantFullList: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DefaultServersForNetwork(tt.capabilities)

			if tt.wantFullList && len(got) != len(DefaultServers) {
				t.Errorf("got %d servers, want the full list of %d", len(got), len(DefaultServers))
			}

			present := make(map[string]bool, len(got))
			for _, server := range got {
				present[server.Address] = true
				if tt.excluded == nil {
					continue
				}
				if addr, err := netip.ParseAddr(server.Address); err == nil && tt.excluded(addr) {
					t.Errorf("server %+v should have been filtered out", server)
				}
			}

			for _, address := range tt.mustKeep {
				if !present[address] {
					t.Errorf("server %q was dropped", address)
				}
			}
		})
	}
}

// Equivalent spellings of one server must collapse into a single entry, so a
// bracketed IPv6 literal is not benchmarked twice alongside its bare form.
func TestParseServersDeduplicatesEquivalentSpellings(t *testing.T) {
	got := mustParseServers(t,
		"2606:4700:4700::1111, udp://[2606:4700:4700::1111], [2606:4700:4700::1111]",
	)

	want := []Server{
		{
			Name:     "2606:4700:4700::1111 (UDP)",
			Address:  "2606:4700:4700::1111",
			Protocol: UDP,
		},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d servers %+v, want %d", len(got), got, len(want))
	}
	if got[0] != want[0] {
		t.Errorf("server = %+v, want %+v", got[0], want[0])
	}
}

// The same address under different protocols is not a duplicate.
func TestParseServersKeepsSameHostAcrossProtocols(t *testing.T) {
	got := mustParseServers(t, "dns.google, tls://dns.google")

	if len(got) != 2 {
		t.Fatalf("got %d servers %+v, want 2", len(got), got)
	}
	if got[0].Protocol != UDP || got[1].Protocol != DOT {
		t.Errorf("got protocols %q/%q, want udp/dot", got[0].Protocol, got[1].Protocol)
	}
}

// A custom port is kept separately from the host, shown in the display name,
// and dropped when it merely restates the protocol default.
func TestParseServersPorts(t *testing.T) {
	tests := []struct {
		entry string
		want  Server
	}{
		{"192.168.1.1:5353", Server{Name: "192.168.1.1:5353 (UDP)", Address: "192.168.1.1", Port: "5353", Protocol: UDP}},
		{"udp://192.168.1.1:5353", Server{Name: "192.168.1.1:5353 (UDP)", Address: "192.168.1.1", Port: "5353", Protocol: UDP}},
		{"router.lan:5353", Server{Name: "router.lan:5353 (UDP)", Address: "router.lan", Port: "5353", Protocol: UDP}},
		{"[2001:db8::1]:5353", Server{Name: "[2001:db8::1]:5353 (UDP)", Address: "2001:db8::1", Port: "5353", Protocol: UDP}},
		{"tls://dns.example:8853", Server{Name: "dns.example:8853 (DoT)", Address: "dns.example", Port: "8853", Protocol: DOT}},
		{"tls://[2001:db8::1]:8853", Server{Name: "[2001:db8::1]:8853 (DoT)", Address: "2001:db8::1", Port: "8853", Protocol: DOT}},
		// The default port is not a custom port.
		{"8.8.8.8:53", Server{Name: "8.8.8.8 (UDP)", Address: "8.8.8.8", Protocol: UDP}},
		{"tls://dns.google:853", Server{Name: "dns.google (DoT)", Address: "dns.google", Protocol: DOT}},
		// 853 is only the default for DoT; on UDP it is a custom port.
		{"8.8.8.8:853", Server{Name: "8.8.8.8:853 (UDP)", Address: "8.8.8.8", Port: "853", Protocol: UDP}},
		// A bare IPv6 literal is never split at its last colon.
		{"2001:db8::1:5353", Server{Name: "2001:db8::1:5353 (UDP)", Address: "2001:db8::1:5353", Protocol: UDP}},
		// DoH keeps its port inside the endpoint URL.
		{"https://doh.example:8443/dns-query", Server{Name: "doh.example:8443 (DoH)", Address: "https://doh.example:8443/dns-query", Protocol: DOH}},
		{"HTTPS://doh.example/dns-query", Server{Name: "doh.example (DoH)", Address: "https://doh.example/dns-query", Protocol: DOH}},
	}

	for _, tt := range tests {
		t.Run(tt.entry, func(t *testing.T) {
			got := mustParseServers(t, tt.entry)
			if len(got) != 1 {
				t.Fatalf("got %d servers %+v, want 1", len(got), got)
			}
			if got[0] != tt.want {
				t.Errorf("got %+v, want %+v", got[0], tt.want)
			}
		})
	}
}

// The default port spelled out and left implicit are the same server.
func TestParseServersDeduplicatesDefaultPort(t *testing.T) {
	got := mustParseServers(t, "8.8.8.8, 8.8.8.8:53, udp://8.8.8.8:53, 8.8.8.8:5353")
	if len(got) != 2 {
		t.Fatalf("got %d servers %+v, want 2 (default port and :5353)", len(got), got)
	}
}

// An entry that cannot be understood is reported, not benchmarked as a UDP
// server whose "hostname" is the whole mistyped string.
func TestParseServersRejectsInvalidEntries(t *testing.T) {
	invalidEntries := []string{
		"tcp://223.5.5.5",        // unsupported scheme
		"quic://dns.adguard.com", // unsupported scheme
		"http://dns.google/dns-query",
		"sdns://AgcAAAAAAAAA",
		"https://",             // no host
		"h3:///dns-query",      // no host
		"tls://",               // no host
		"tls://dns.google/",    // path on a host-only scheme
		"dns.google/dns-query", // path without a scheme
		"8.8.8.8:0",            // port out of range
		"8.8.8.8:65536",        // port out of range
		"8.8.8.8:dns",          // non-numeric port
		"8.8.8.8:",             // empty port
		":53",                  // empty host
		"[not-an-ip]",          // brackets are for IP literals only
		"[2001:db8::1]:",       // empty port
		"dns google",           // whitespace inside a host
	}

	for _, entry := range invalidEntries {
		t.Run(entry, func(t *testing.T) {
			servers, invalid := ParseServers(entry)
			if len(servers) != 0 {
				t.Errorf("accepted as %+v", servers)
			}
			if len(invalid) != 1 || invalid[0] != entry {
				t.Errorf("invalid = %q, want [%q]", invalid, entry)
			}
		})
	}
}

// Valid entries survive alongside invalid ones, and every invalid entry is
// reported so the user can fix them all in one go.
func TestParseServersReportsEveryInvalidEntry(t *testing.T) {
	servers, invalid := ParseServers("1.1.1.1, tcp://1.1.1.1, tls://dns.google, 8.8.8.8:99999")
	if len(servers) != 2 {
		t.Errorf("got %d servers %+v, want 2", len(servers), servers)
	}
	want := []string{"tcp://1.1.1.1", "8.8.8.8:99999"}
	if len(invalid) != len(want) || invalid[0] != want[0] || invalid[1] != want[1] {
		t.Errorf("invalid = %q, want %q", invalid, want)
	}
}

func TestServerHostPort(t *testing.T) {
	tests := []struct {
		server Server
		want   string
	}{
		{Server{Address: "1.1.1.1"}, "1.1.1.1"},
		{Server{Address: "1.1.1.1", Port: "5353"}, "1.1.1.1:5353"},
		{Server{Address: "2001:db8::1"}, "2001:db8::1"},
		{Server{Address: "2001:db8::1", Port: "5353"}, "[2001:db8::1]:5353"},
		{Server{Address: "https://dns.google/dns-query", Protocol: DOH}, "https://dns.google/dns-query"},
	}
	for _, tt := range tests {
		if got := tt.server.HostPort(); got != tt.want {
			t.Errorf("%+v.HostPort() = %q, want %q", tt.server, got, tt.want)
		}
	}
}
