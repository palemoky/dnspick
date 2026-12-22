package dnsbench

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// startTestDNS starts a local UDP DNS server that replies via handler and returns its listen address.
func startTestDNS(t *testing.T, handler dns.HandlerFunc) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: handler}
	go srv.ActivateAndServe()
	t.Cleanup(func() { srv.Shutdown() })
	return pc.LocalAddr().String()
}

func TestReusableExchange(t *testing.T) {
	var calls atomic.Int32
	addr := startTestDNS(t, func(w dns.ResponseWriter, r *dns.Msg) {
		calls.Add(1)
		m := new(dns.Msg)
		m.SetReply(r)
		rr, _ := dns.NewRR(r.Question[0].Name + " 60 IN A 1.2.3.4")
		m.Answer = append(m.Answer, rr)
		w.WriteMsg(m)
	})

	client := &dns.Client{Net: "udp", Timeout: time.Second}
	q, closeFn := reusableExchange(client, addr)
	defer closeFn()

	for i := range 3 {
		d, err := q("example.com")
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		// Only a negative duration is wrong. Windows derives its monotonic clock
		// from the interrupt timer, which advances in ticks of up to 15.6ms, so a
		// loopback query that finishes inside one tick legitimately measures 0s.
		if d < 0 {
			t.Fatalf("query %d: negative duration %v", i, d)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("server received %d queries, want 3", got)
	}
}

func TestReusableExchangeServfail(t *testing.T) {
	addr := startTestDNS(t, func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Rcode = dns.RcodeServerFailure
		w.WriteMsg(m)
	})

	client := &dns.Client{Net: "udp", Timeout: time.Second}
	q, closeFn := reusableExchange(client, addr)
	defer closeFn()

	if _, err := q("example.com"); err == nil {
		t.Fatal("expected error for SERVFAIL rcode")
	}
}

// An unanswered query is a lost query. It must be sent once and reported as a
// failure after one timeout, not resent behind the caller's back.
func TestReusableExchangeDoesNotRetryTimeouts(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()

	var received atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
			received.Add(1) // swallow the query, never answer
		}
	}()

	const timeout = 150 * time.Millisecond
	q, closeFn := reusableExchange(&dns.Client{Net: "udp", Timeout: timeout}, pc.LocalAddr().String())
	defer closeFn()

	// The first query dials a fresh socket; the second reuses it. Neither may
	// be retried.
	for i := range 2 {
		start := time.Now()
		if _, err := q("example.com"); err == nil {
			t.Fatalf("query %d: expected a timeout error", i)
		}
		if wall := time.Since(start); wall >= 2*timeout {
			t.Errorf("query %d took %v, want about one timeout (%v)", i, wall, timeout)
		}
	}

	time.Sleep(50 * time.Millisecond) // let the listener drain
	if got := received.Load(); got != 2 {
		t.Errorf("server received %d packets for 2 queries, want 2 (no retries)", got)
	}
}

// A server that drops a query must be charged a failure for it, even though a
// retry would have been answered.
func TestReusableExchangeReportsLostQuery(t *testing.T) {
	var calls atomic.Int32
	addr := startTestDNS(t, func(w dns.ResponseWriter, r *dns.Msg) {
		if calls.Add(1) == 1 {
			return // drop the first query
		}
		m := new(dns.Msg)
		m.SetReply(r)
		w.WriteMsg(m)
	})

	q, closeFn := reusableExchange(&dns.Client{Net: "udp", Timeout: 150 * time.Millisecond}, addr)
	defer closeFn()

	if _, err := q("example.com"); err == nil {
		t.Fatal("the dropped query was reported as a success")
	}
	if _, err := q("example.com"); err != nil {
		t.Fatalf("the following query should succeed on a fresh socket: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("server received %d queries, want 2", got)
	}
}

// A connection the peer closed while it sat idle is not the server failing a
// query: reconnect and retry once, transparently.
func TestReusableExchangeRetriesStaleConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var calls atomic.Int32
	srv := &dns.Server{Listener: ln, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		calls.Add(1)
		m := new(dns.Msg)
		m.SetReply(r)
		w.WriteMsg(m)
		w.Close() // hang up after every answer
	})}
	go srv.ActivateAndServe()
	t.Cleanup(func() { srv.Shutdown() })

	q, closeFn := reusableExchange(&dns.Client{Net: "tcp", Timeout: time.Second}, ln.Addr().String())
	defer closeFn()

	for i := range 3 {
		if _, err := q("example.com"); err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("server answered %d queries, want 3", got)
	}
}

// DoH must go out directly, like every other protocol, even when the machine
// has a proxy configured in its environment.
func TestDoHTransportIgnoresProxyEnvironment(t *testing.T) {
	rt := newDoHTransport()
	if rt.Proxy != nil {
		t.Error("DoH transport has a proxy function; it must dial directly")
	}
	if http.RoundTripper(rt) == http.DefaultTransport {
		t.Error("DoH transport is the shared http.DefaultTransport; each server needs its own")
	}
	if other := newDoHTransport(); other == rt {
		t.Error("newDoHTransport returned the same transport twice")
	}
}

func TestDohQuery(t *testing.T) {
	client := &http.Client{Timeout: time.Second}

	// dnsWireReply parses the wire-format query from the request and builds a reply message with the given Rcode.
	dnsWireReply := func(t *testing.T, r *http.Request, rcode int) []byte {
		t.Helper()
		body, _ := io.ReadAll(r.Body)
		req := new(dns.Msg)
		if err := req.Unpack(body); err != nil {
			t.Fatalf("server failed to unpack request: %v", err)
		}
		reply := new(dns.Msg)
		reply.SetReply(req)
		reply.Rcode = rcode
		b, err := reply.Pack()
		if err != nil {
			t.Fatalf("pack reply: %v", err)
		}
		return b
	}

	t.Run("valid", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/dns-message")
			w.Write(dnsWireReply(t, r, dns.RcodeSuccess))
		}))
		defer srv.Close()
		if err := dohQuery(client, srv.URL, "example.com"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("nxdomain rcode", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(dnsWireReply(t, r, dns.RcodeNameError))
		}))
		defer srv.Close()
		if err := dohQuery(client, srv.URL, "example.com"); err == nil {
			t.Fatal("expected error for NXDOMAIN rcode")
		}
	})

	t.Run("http error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		if err := dohQuery(client, srv.URL, "example.com"); err == nil {
			t.Fatal("expected error for HTTP 500")
		}
	})

	t.Run("garbage body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("not a dns message"))
		}))
		defer srv.Close()
		if err := dohQuery(client, srv.URL, "example.com"); err == nil {
			t.Fatal("expected error for non-wire body")
		}
	})
}

// The address family a hostname resolves to must follow what the local network
// can actually reach, with IPv4 preferred when both are available.
func TestSelectResolvedHost(t *testing.T) {
	const (
		v4 = "192.0.2.1"
		v6 = "2001:db8::1"
	)

	tests := []struct {
		name         string
		addrs        []string
		capabilities NetworkCapabilities
		want         string
	}{
		{"IPv6-only network takes the AAAA", []string{v4, v6}, NetworkCapabilities{IPv6: true}, v6},
		{"IPv4-only network takes the A", []string{v6, v4}, NetworkCapabilities{IPv4: true}, v4},
		{"dual stack prefers IPv4", []string{v6, v4}, NetworkCapabilities{IPv4: true, IPv6: true}, v4},
		// Neither family detected: the probe is likelier to be wrong than the
		// host to be unreachable, so dial something rather than nothing.
		{"no usable family falls back to the first address", []string{v6, v4}, NetworkCapabilities{}, v6},
		{"nothing resolved", nil, NetworkCapabilities{IPv4: true}, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectResolvedHost(tt.addrs, tt.capabilities)
			if got != tt.want {
				t.Errorf("selectResolvedHost(%v, %+v) = %q, want %q", tt.addrs, tt.capabilities, got, tt.want)
			}
		})
	}
}
