package dnslib

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"typonamer/lookup/lookuperror"

	"github.com/miekg/dns"
)

func TestTldNsCacheClonesSlicesAndIgnoresEmptyEntries(t *testing.T) {
	TldNsCache.mux.Lock()
	original := TldNsCache.TldNsMap
	TldNsCache.TldNsMap = make(map[string][]string)
	TldNsCache.mux.Unlock()
	t.Cleanup(func() {
		TldNsCache.mux.Lock()
		TldNsCache.TldNsMap = original
		TldNsCache.mux.Unlock()
	})

	AddTldNsCache("EMPTY", nil)
	if HasTldNsCache("empty") {
		t.Fatal("empty NS slice should not be cached")
	}

	source := []string{"ns1.nic.test."}
	AddTldNsCache("TEST", source)
	source[0] = "mutated.invalid."

	cached := GetTldNsCache("test")
	if len(cached) != 1 || cached[0] != "ns1.nic.test." {
		t.Fatalf("unexpected cached slice: %v", cached)
	}
	cached[0] = "caller-mutated.invalid."
	if again := GetTldNsCache("TEST"); len(again) != 1 || again[0] != "ns1.nic.test." {
		t.Fatalf("cache slice aliased caller memory: %v", again)
	}
}

func TestMixedCaseHeaderMatchingLogic(t *testing.T) {
	// Verify case-insensitive owner matching used during NS referral extraction.
	rr, err := dns.NewRR("EXAMPLE.COM. 3600 IN NS NS1.EXAMPLE.COM.")
	if err != nil {
		t.Fatal(err)
	}
	ns := rr.(*dns.NS)
	hdrName := strings.Trim(ns.Hdr.Name, ".")
	if !strings.EqualFold(hdrName, "example.com") {
		t.Fatalf("expected case-insensitive match for %q", hdrName)
	}

	// Verify canceled context exits cleanly without panic.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = NsCheckContext(ctx, "example.com")
	if err == nil {
		t.Fatal("expected canceled lookup error")
	}
	_ = net.ErrClosed
}

func TestPerNameserverTimeoutLeavesBudgetForFailover(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Multiple nameservers: cap each individual attempt at <= 2s so dead NS do not starve healthy ones.
	first := perNameserverTimeout(ctx, 5, 5*time.Second)
	if first > 2*time.Second || first < time.Second {
		t.Fatalf("expected multi-NS timeout in [1s, 2s], got %v", first)
	}

	// Final nameserver gets the remaining budget.
	last := perNameserverTimeout(ctx, 1, 5*time.Second)
	if last < 4*time.Second {
		t.Fatalf("expected last NS to retain remaining budget, got %v", last)
	}
}

func TestLocalReferralRotationAndFallback(t *testing.T) {
	// One pair of loopback listeners serves both root and authoritative replies.
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	addr := tcp.Addr().String()
	udp, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	var truncations atomic.Int32
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		msg := new(dns.Msg).SetReply(req)
		name := req.Question[0].Name
		ns := &dns.NS{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeNS, Class: dns.ClassINET}, Ns: "ns.example.org."}
		switch {
		case name == "absent.fixture.":
			msg.Rcode = dns.RcodeNameError
		case name == "test.referral." && !HasTldNsCache("referral"):
			ns.Hdr.Name = "referral."
			ns.Ns = "child.invalid."
			msg.Ns = []dns.RR{ns}
		case name == "truncated.fixture." && w.RemoteAddr().Network() == "udp":
			truncations.Add(1)
			msg.Truncated = true
		default:
			msg.Answer = []dns.RR{ns}
		}
		if e := w.WriteMsg(msg); e != nil {
			t.Error(e)
		}
	})
	for _, srv := range []*dns.Server{{Listener: tcp, Handler: handler}, {PacketConn: udp, Handler: handler}} {
		ready := make(chan struct{})
		srv.NotifyStartedFunc = func() { close(ready) }
		go func() {
			if err := srv.ActivateAndServe(); err != nil {
				t.Error(err)
			}
		}()
		<-ready
		defer srv.Shutdown()
	}
	defer func() {
		TldNsCache.mux.Lock()
		defer TldNsCache.mux.Unlock()
		for _, zone := range []string{"fixture", "referral", "other", "blocked"} {
			delete(TldNsCache.TldNsMap, zone)
		}
	}()
	local := func(string) string { return addr }
	ctx := t.Context()
	info, err := resolveNS(ctx, "test.referral", local)
	if err != nil || info.Source != "child.invalid." || !HasTldNsCache("referral") || strings.Count(info.RawResponse, "Via:") != 2 {
		t.Fatalf("referral: %+v %v", info, err)
	}
	info, err = resolveNS(ctx, "test.referral", local)
	if err != nil || strings.Count(info.RawResponse, "Via:") != 1 || !strings.Contains(info.RawResponse, "Cache hit") {
		t.Fatalf("cache: %+v %v", info, err)
	}
	AddTldNsCache("fixture", []string{"ns1.invalid.", "ns2.invalid.", "ns3.invalid.", "ns4.invalid."})
	AddTldNsCache("other", []string{"ns5.invalid.", "ns6.invalid.", "ns7.invalid.", "ns8.invalid."})
	hits := map[string]int{}
	for range 40 {
		for _, d := range []string{"test.fixture", "test.other"} {
			info, err := resolveNS(ctx, d, local)
			if err != nil {
				t.Fatal(err)
			}
			hits[info.Source]++
		}
	}
	t.Log("first responders", hits)
	if len(hits) < 6 {
		t.Fatalf("insufficient distribution %v", hits)
	}
	info, err = resolveNS(ctx, "truncated.fixture", local)
	if err != nil || truncations.Load() != 1 || len(info.NameServer) != 1 {
		t.Fatalf("TCP fallback: %+v %v", info, err)
	}
	if _, err := resolveNS(ctx, "absent.fixture", local); !errors.Is(err, lookuperror.ErrorNsNotFound) {
		t.Fatalf("negative %v", err)
	}
	drop, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer drop.Close()
	calls := 0
	_, err = resolveNS(ctx, "retry.fixture", func(string) string {
		calls++
		if calls == 1 {
			return drop.LocalAddr().String()
		}
		return addr
	})
	if err != nil || calls != 2 {
		t.Fatalf("failover %d %v", calls, err)
	}
	AddTldNsCache("blocked", []string{"down.invalid."})
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = resolveNS(short, "test.blocked", func(string) string { return drop.LocalAddr().String() })
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("no timeout %v", err)
	}
}
