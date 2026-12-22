// Package dnsbench provides a concurrent benchmarking engine for DNS servers:
// concurrent queries, connection reuse, result aggregation and scoring. It
// contains no command-line or terminal presentation logic.
package dnsbench

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// Protocol identifies the DNS transport used by a server.
type Protocol string

// Supported protocols.
const (
	UDP  Protocol = "udp"
	DOT  Protocol = "dot"
	DOH  Protocol = "doh"
	DOH3 Protocol = "doh3" // DNS-over-HTTPS carried over HTTP/3 (QUIC)
)

// Default ports for the protocols whose address is a bare host.
const (
	defaultUDPPort = "53"
	defaultDoTPort = "853"
)

// Server describes a DNS server to be tested.
type Server struct {
	Name     string
	Address  string // IP or hostname (UDP, DoT), or the https:// endpoint (DoH, DoH3)
	Port     string // non-default port for UDP/DoT; empty means the protocol default
	Protocol Protocol
	IsSystem bool // whether this is the detected system default DNS
}

// HostPort returns the address as it is displayed and reported: the bare
// Address, or host:port when a non-default port is set.
func (s Server) HostPort() string {
	if s.Port == "" {
		return s.Address
	}
	return net.JoinHostPort(s.Address, s.Port)
}

// portOr returns the server's custom port, or def when none is set.
func (s Server) portOr(def string) string {
	if s.Port == "" {
		return def
	}
	return s.Port
}

// Domain categories. These are stable internal keys; use CategoryLabel for
// localized display text.
const (
	CategoryDomestic = "domestic"
	CategoryForeign  = "foreign"
	CategoryCustom   = "custom"
)

// Domain is a test domain with its category.
type Domain struct{ Name, Category string }

// DefaultDomains is the built-in list of test domains (a balanced selection per category, deduplicated across same-company domains).
var DefaultDomains = []Domain{
	{"baidu.com", CategoryDomestic},
	{"qq.com", CategoryDomestic},
	{"taobao.com", CategoryDomestic},
	{"jd.com", CategoryDomestic},
	{"bilibili.com", CategoryDomestic},
	{"douyin.com", CategoryDomestic},
	{"weibo.com", CategoryDomestic},
	{"163.com", CategoryDomestic},
	{"zhihu.com", CategoryDomestic},
	{"aliyun.com", CategoryDomestic},

	{"google.com", CategoryForeign},
	{"youtube.com", CategoryForeign},
	{"github.com", CategoryForeign},
	{"facebook.com", CategoryForeign},
	{"x.com", CategoryForeign},
	{"apple.com", CategoryForeign},
	{"chatgpt.com", CategoryForeign},
	{"bing.com", CategoryForeign},
	{"tiktok.com", CategoryForeign},
	{"cloudflare.com", CategoryForeign},
}

// DefaultServers is the built-in list of default DNS servers.
var DefaultServers = []Server{
	{Name: "AliDNS 1 (UDP)", Address: "223.5.5.5", Protocol: UDP},
	{Name: "AliDNS 2 (UDP)", Address: "223.6.6.6", Protocol: UDP},
	{Name: "BaiduDNS (UDP)", Address: "180.76.76.76", Protocol: UDP},
	{Name: "DNSPod 1 (UDP)", Address: "119.28.28.28", Protocol: UDP},
	{Name: "DNSPod 2 (UDP)", Address: "119.29.29.29", Protocol: UDP},
	{Name: "114DNS 1 (UDP)", Address: "114.114.114.114", Protocol: UDP},
	{Name: "114DNS 2 (UDP)", Address: "114.114.115.115", Protocol: UDP},
	{Name: "Bytedance 1 (UDP)", Address: "180.184.1.1", Protocol: UDP},
	{Name: "Bytedance 2 (UDP)", Address: "180.184.2.2", Protocol: UDP},
	{Name: "OneDNS 1 (UDP)", Address: "117.50.10.10", Protocol: UDP},
	{Name: "OneDNS 2 (UDP)", Address: "52.80.52.52", Protocol: UDP},
	{Name: "Google 1 (UDP)", Address: "8.8.8.8", Protocol: UDP},
	{Name: "Google 2 (UDP)", Address: "8.8.4.4", Protocol: UDP},
	{Name: "Cloudflare 1 (UDP)", Address: "1.1.1.1", Protocol: UDP},
	{Name: "Cloudflare 2 (UDP)", Address: "1.0.0.1", Protocol: UDP},
	{Name: "OpenDNS 1 (UDP)", Address: "208.67.222.222", Protocol: UDP},
	{Name: "OpenDNS 2 (UDP)", Address: "208.67.220.220", Protocol: UDP},
	{Name: "Quad9 (UDP)", Address: "9.9.9.9", Protocol: UDP},

	// Plain DNS over IPv6.
	{Name: "AliDNS 1 (UDP/IPv6)", Address: "2400:3200::1", Protocol: UDP},
	{Name: "AliDNS 2 (UDP/IPv6)", Address: "2400:3200:baba::1", Protocol: UDP},
	{Name: "Google 1 (UDP/IPv6)", Address: "2001:4860:4860::8888", Protocol: UDP},
	{Name: "Google 2 (UDP/IPv6)", Address: "2001:4860:4860::8844", Protocol: UDP},
	{Name: "Cloudflare 1 (UDP/IPv6)", Address: "2606:4700:4700::1111", Protocol: UDP},
	{Name: "Cloudflare 2 (UDP/IPv6)", Address: "2606:4700:4700::1001", Protocol: UDP},
	{Name: "Quad9 1 (UDP/IPv6)", Address: "2620:fe::fe", Protocol: UDP},
	{Name: "Quad9 2 (UDP/IPv6)", Address: "2620:fe::9", Protocol: UDP},

	{Name: "AliDNS (DoT)", Address: "dns.alidns.com", Protocol: DOT},
	{Name: "DNSPod (DoT)", Address: "dot.pub", Protocol: DOT},
	{Name: "Google (DoT)", Address: "dns.google", Protocol: DOT},
	{Name: "Cloudflare (DoT)", Address: "one.one.one.one", Protocol: DOT},
	{Name: "Quad9 (DoT)", Address: "dns.quad9.net", Protocol: DOT},

	// All DoH servers use the RFC 8484 standard /dns-query endpoint (wire-format, application/dns-message).
	{Name: "AliDNS (DoH)", Address: "https://dns.alidns.com/dns-query", Protocol: DOH},
	{Name: "DNSPod (DoH)", Address: "https://doh.pub/dns-query", Protocol: DOH},
	{Name: "Cloudflare (DoH)", Address: "https://cloudflare-dns.com/dns-query", Protocol: DOH},
	{Name: "Google (DoH)", Address: "https://dns.google/dns-query", Protocol: DOH},
	{Name: "Quad9 (DoH)", Address: "https://dns.quad9.net/dns-query", Protocol: DOH},

	// DoH3 (DNS-over-HTTP/3). Same RFC 8484 /dns-query endpoint, carried over QUIC.
	{Name: "AliDNS (DoH3)", Address: "https://dns.alidns.com/dns-query", Protocol: DOH3},
	{Name: "Cloudflare (DoH3)", Address: "https://cloudflare-dns.com/dns-query", Protocol: DOH3},
	{Name: "Google (DoH3)", Address: "https://dns.google/dns-query", Protocol: DOH3},
}

// ParseServers parses a comma-separated custom server list, inferring each
// server's protocol from its URL scheme, preserving input order and skipping
// duplicates:
//
//	h3://host/path     -> DoH3 (rewritten to https:// for the request)
//	https://host/path  -> DoH
//	tls://host[:port]  -> DoT (host used for TLS SNI; port defaults to 853)
//	udp://host[:port]  -> UDP (port defaults to 53)
//	host[:port] or IP  -> UDP
//
// An IPv6 literal with a port must be bracketed: [2001:db8::1]:5353.
//
// Entries that cannot be parsed (an unsupported scheme such as tcp://, a bad
// port, a malformed host) are returned in invalid rather than being guessed at,
// so a typo is reported instead of silently benchmarking something else.
func ParseServers(raw string) (servers []Server, invalid []string) {
	seen := make(map[string]struct{})
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		s, ok := parseServer(entry)
		if !ok {
			invalid = append(invalid, entry)
			continue
		}
		// Deduplicate on the parsed result rather than the raw text, so that
		// equivalent spellings of one server collapse into a single entry
		// (e.g. "2606:4700:4700::1111" and "udp://[2606:4700:4700::1111]").
		key := string(s.Protocol) + "|" + s.Address + "|" + s.Port
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		servers = append(servers, s)
	}
	return servers, invalid
}

// parseServer turns a single user-supplied entry into a Server. ok is false
// when the entry uses an unsupported scheme or is malformed.
func parseServer(entry string) (Server, bool) {
	scheme, rest, hasScheme := strings.Cut(entry, "://")
	if !hasScheme {
		return parseHostServer(entry, UDP, defaultUDPPort)
	}

	switch strings.ToLower(scheme) {
	case "h3":
		// HTTP/3 transport requires an https URL; rewrite the scheme but keep
		// the rest of the endpoint intact.
		return parseURLServer("https://"+rest, DOH3)
	case "https":
		return parseURLServer("https://"+rest, DOH)
	case "tls":
		return parseHostServer(rest, DOT, defaultDoTPort)
	case "udp":
		return parseHostServer(rest, UDP, defaultUDPPort)
	default:
		return Server{}, false
	}
}

// parseURLServer builds a DoH/DoH3 server from its https:// endpoint.
func parseURLServer(endpoint string, p Protocol) (Server, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return Server{}, false
	}
	return Server{Name: customName(u.Host, p), Address: endpoint, Protocol: p}, true
}

// parseHostServer builds a UDP/DoT server from "host", "host:port", an IP
// literal or a bracketed IPv6 literal with an optional port. A port equal to
// the protocol default is dropped so both spellings name the same server.
func parseHostServer(raw string, p Protocol, defaultPort string) (Server, bool) {
	host, port, ok := splitHostPort(raw)
	if !ok {
		return Server{}, false
	}
	if port == defaultPort {
		port = ""
	}
	s := Server{Address: host, Port: port, Protocol: p}
	s.Name = customName(s.HostPort(), p)
	return s, true
}

// splitHostPort separates an optional port from a host. The forms accepted are
// an IP literal ("1.1.1.1", "2606:4700:4700::1111"), a bracketed IP literal
// ("[2606:4700:4700::1111]"), and "host:port" / "[ipv6]:port". A bare IPv6
// literal is never split: its colons are part of the address.
func splitHostPort(raw string) (host, port string, ok bool) {
	if _, err := netip.ParseAddr(raw); err == nil {
		return raw, "", true
	}
	if len(raw) >= 2 && raw[0] == '[' && raw[len(raw)-1] == ']' {
		inner := raw[1 : len(raw)-1]
		if _, err := netip.ParseAddr(inner); err != nil {
			return "", "", false
		}
		return inner, "", true
	}

	host = raw
	if strings.Contains(raw, ":") {
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", "", false
		}
		host, port = h, strconv.Itoa(n) // normalizes the spelling ("0053" -> "53")
	}
	if !validHost(host) {
		return "", "", false
	}
	return host, port, true
}

// validHost reports whether host is an IP literal or looks like a hostname.
// It exists to reject leftovers of a mistyped entry (a path, a stray scheme,
// whitespace), not to enforce every rule of RFC 1123.
func validHost(host string) bool {
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	if host[0] == '.' || host[0] == '-' {
		return false
	}
	for _, r := range host {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// customName builds a display name for a user-supplied server, e.g.
// "dns.google (DoT)".
func customName(host string, p Protocol) string {
	label := map[Protocol]string{UDP: "UDP", DOT: "DoT", DOH: "DoH", DOH3: "DoH3"}[p]
	return host + " (" + label + ")"
}
