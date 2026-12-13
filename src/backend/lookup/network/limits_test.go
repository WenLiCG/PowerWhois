package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"typonamer/config"
	"typonamer/lookup/lookuperror"
)

func TestAnonymousLookupsLeaveCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	public := WithPublic(ctx)
	for i := 0; i < 3; i++ {
		release, err := Acquire(public, "rdap")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}

	blocked, stop := context.WithTimeout(public, 60*time.Millisecond)
	defer stop()
	if release, err := Acquire(blocked, "rdap"); !errors.Is(err, context.DeadlineExceeded) {
		if release != nil {
			release()
		}
		t.Fatalf("fourth anonymous request should wait, got %v", err)
	}

	release, err := Acquire(ctx, "rdap")
	if err != nil {
		t.Fatalf("authenticated work could not use the fourth slot: %v", err)
	}
	defer release()
}

func TestRetryAfterAndCancellation(t *testing.T) {
	RetryAfter("rdap", "fixture", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err := Wait(ctx, "rdap", "fixture"); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, lookuperror.ErrorQueueTimeout) {
		t.Fatal("ignored Retry-After or deadline")
	}
	until := time.Now().Add(time.Second).UTC().Format(time.RFC1123)
	RetryAfter("rdap", "date-fixture", until)
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if Wait(ctx2, "rdap", "date-fixture") != context.Canceled {
		t.Fatal("ignored cancellation")
	}

	// Oversized Retry-After headers are capped so an upstream cannot stall workers indefinitely.
	RetryAfter("rdap", "capped-fixture", "86400")
	mu.Lock()
	remaining := time.Until(next["rdap:capped-fixture"])
	delete(next, "rdap:capped-fixture")
	mu.Unlock()
	if remaining <= 0 || remaining > maxRetryAfter+time.Second {
		t.Fatalf("RetryAfter was not bounded: %v", remaining)
	}
}

func TestResponseBoundaries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, strings.Repeat("x", 2*1024*1024+1)) }))
	defer server.Close()
	client := &http.Client{Transport: Transport{Base: http.DefaultTransport, Protocol: "fixture"}}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err = io.ReadAll(resp.Body); err == nil {
		t.Fatal("unbounded response")
	}
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("untrusted")) }))
	defer tls.Close()
	if resp, err := client.Get(tls.URL); err == nil {
		resp.Body.Close()
		t.Fatal("accepted untrusted TLS certificate")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", slow.URL, nil)
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("ignored timeout")
	}
}

func TestSOCKS5RequiresConfiguredHostAndPort(t *testing.T) {
	for _, cfg := range []config.Config{
		{SocketProxyHost: "  ", SocketProxyPort: 1080},
		{SocketProxyHost: "127.0.0.1", SocketProxyPort: 0},
		{SocketProxyHost: "::1", SocketProxyPort: 65536},
		{SocketProxyHost: "http://proxy.example", SocketProxyPort: 22228},
	} {
		if _, err := SOCKS5Dialer(cfg); !errors.Is(err, lookuperror.ErrorProxyNotConfigured) {
			t.Fatalf("invalid endpoint accepted: %v", err)
		}
	}
}

func TestAcquireWakesImmediatelyOnRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	releases := make([]func(), 0, 4)
	for i := 0; i < 4; i++ {
		rel, err := Acquire(ctx, "rdap")
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			if rel != nil {
				rel()
			}
		}
	}()

	acquired := make(chan time.Time, 1)
	go func() {
		rel, err := Acquire(ctx, "rdap")
		if err != nil {
			t.Errorf("waiter failed: %v", err)
			return
		}
		at := time.Now()
		rel() // Return the shared slot before the next test can start.
		acquired <- at
	}()
	time.Sleep(15 * time.Millisecond)
	releasedAt := time.Now()
	releases[0]()
	releases[0] = nil

	select {
	case got := <-acquired:
		if got.Sub(releasedAt) > 200*time.Millisecond {
			t.Fatalf("event-driven acquire woke too slowly: %v", got.Sub(releasedAt))
		}
	case <-time.After(time.Second):
		t.Fatal("waiter did not wake after release")
	}
}

func TestProxyErrorClassificationAndSanitization(t *testing.T) {
	secret := "super-secret-proxy-pass"
	cases := []struct {
		raw  string
		want string
	}{
		{"socks connect tcp 1.2.3.4:44445->a:443: unexpected protocol version 72", "HTTP 代理端口"},
		{"socks connect tcp 1.2.3.4:22228->a:443: authentication failed", "认证失败"},
		{"socks connect tcp 1.2.3.4:22228->a:443: unknown error connection not allowed by ruleset", "代理拒绝连接"},
		{"dial error with " + secret, "[redacted]"},
	}
	for _, tc := range cases {
		err := classifyProxyError(errors.New(tc.raw), secret)
		if !errors.Is(err, lookuperror.ErrorConnectToProxy) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), secret) {
			t.Fatalf("unexpected proxy classification for %q: %v", tc.raw, err)
		}
	}

	// Point SOCKS5 dialer at a TCP listener that replies HTTP/1.1 400 (simulating an HTTP proxy port like 44445).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, e := ln.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 8)
		_, _ = conn.Read(buf)
		_, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
	}()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = TestSOCKS5Proxy(ctx, config.Config{SocketProxyHost: tcpAddr.IP.String(), SocketProxyPort: tcpAddr.Port})
	if !errors.Is(err, lookuperror.ErrorConnectToProxy) || !strings.Contains(err.Error(), "HTTP 代理端口") {
		t.Fatalf("expected HTTP-port mismatch error, got: %v", err)
	}
}

func TestOrderedRateTurnsNoCanceledReservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const host = "ordered.invalid"
		// A fresh key for each run, including -count and -shuffle.
		mu.Lock()
		delete(last, "rdap:"+host)
		delete(next, "rdap:"+host)
		mu.Unlock()
		start := time.Now()
		if err := Wait(t.Context(), "rdap", host); err != nil {
			t.Fatal(err)
		}
		type grant struct {
			id int
			at time.Duration
		}
		grants := make(chan grant, 8)
		var cancels []context.CancelFunc
		for i := range 8 {
			ctx, cancel := context.WithCancel(t.Context())
			cancels = append(cancels, cancel)
			go func() {
				err := Wait(ctx, "rdap", host)
				if err == nil {
					grants <- grant{i, time.Since(start)}
				} else if !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}()
			synctest.Wait()
		}
		cancels[0]()
		cancels[7]()
		synctest.Wait()
		if err := Wait(t.Context(), "rdap", "other.invalid"); err != nil {
			t.Fatal(err)
		}
		RetryAfter("rdap", host, "1")
		time.Sleep(500 * time.Millisecond)
		RetryAfter("rdap", host, "1")
		time.Sleep(2400 * time.Millisecond)
		synctest.Wait()
		if len(grants) != 6 {
			t.Fatalf("wrong grant count %d", len(grants))
		}
		for i := range 6 {
			got := <-grants
			if got.id != i+1 || got.at != 1500*time.Millisecond+time.Duration(i)*250*time.Millisecond {
				t.Fatalf("wrong turn %d: %+v", i, got)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if waiting["rdap:"+host] != nil {
			t.Fatal("leaked rate waiter")
		}
		delete(last, "rdap:other.invalid")
	})
}

func TestSlotFIFOReservesAdministratorCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pub := WithPublic(t.Context())
		var held []func()
		for range 3 {
			release, err := Acquire(pub, "rdap")
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, release)
		}
		arrivals := make(chan int, 5)
		for i := range 5 {
			ctx := pub
			if i == 4 {
				ctx = t.Context()
			}
			go func() {
				release, err := Acquire(ctx, "rdap")
				if err != nil {
					t.Error(err)
					return
				}
				arrivals <- i
				release()
			}()
			synctest.Wait()
		}
		if got := <-arrivals; got != 4 {
			t.Fatalf("admin blocked: %d", got)
		}
		held[0]()
		for i := range 4 {
			if got := <-arrivals; got != i {
				t.Fatalf("slot %d went to %d", i, got)
			}
		}
		held[1]()
		held[2]()
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if waiting["slots:rdap"] != nil || active["rdap"].total != 0 {
			t.Fatal("leaked slot or waiter")
		}
	})
}

func TestRateTurnsForSingleWHOISHost(t *testing.T) {
	// Exercise both concurrency and rate admission, without real network time.
	for _, parallel := range []int{15, 50} {
		t.Run(fmt.Sprint(parallel), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host := fmt.Sprintf("whois-%d.invalid", parallel)
				mu.Lock()
				delete(last, "whois:"+host)
				mu.Unlock()
				work := make(chan int, 240)
				for i := range 240 {
					work <- i
				}
				close(work)
				done := make(chan int, 240)
				start := time.Now()
				for range parallel {
					go func() {
						for n := range work {
							ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
							release, err := Acquire(ctx, "whois")
							if err == nil {
								err = Wait(ctx, "whois", host)
								release()
							}
							cancel()
							if err != nil {
								t.Error(err)
							}
							done <- n
						}
					}()
				}
				for range 240 {
					<-done
				}
				if elapsed := time.Since(start); elapsed != 239*time.Second/2 {
					t.Fatalf("unexpected duration %v", elapsed)
				}
			})
		})
	}
}
