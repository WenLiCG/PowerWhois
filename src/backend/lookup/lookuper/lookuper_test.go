package lookuper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"typonamer/config"
	"typonamer/constant"
	"typonamer/lookup/lookuperror"
	"typonamer/lookup/lookupinfo"
	"typonamer/lookup/network"
)

func TestStatusEvidence(t *testing.T) {
	cases := []struct {
		name, kind string
		err        error
		ns         []string
		want       string
	}{
		{"DNS absence", constant.LookupTypeDNS, lookuperror.ErrorNsNotFound, nil, "unknown"},
		{"DNS failure", constant.LookupTypeDNS, lookuperror.ErrorDnsServerFailed, nil, "error"},
		{"timeout", constant.LookupTypeRDAP, context.DeadlineExceeded, nil, "timeout"},
		{"explicit not found", constant.LookupTypeRDAP, lookuperror.ErrorWhoisNotFound, nil, "not_found"},
		{"redacted positive", constant.LookupTypeRDAP, nil, nil, "registered"},
		{"DNS delegated", constant.LookupTypeDNS, nil, []string{"ns.example.com"}, "registered"},
		{"parse error", constant.LookupTypeWhois, lookuperror.ErrorParseWhoisResponse, nil, "unknown"},
		{"unhandled error", "custom", errors.New("bad response"), nil, "error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Result("example.com", lookupinfo.DomainInfo{LookupType: c.kind, NameServer: c.ns, Source: "fixture"}, c.err)
			if r.Status != c.want || r.Source != "fixture" || r.QueriedAt == "" {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestUnsupportedTLDKeepsLocalEvidence(t *testing.T) {
	for _, mode := range []string{constant.WhoisQuery, constant.WhoisQueryWithProxy} {
		r := Query(context.Background(), "google.cf", mode, 1, 0)
		if r.Status != "unknown" || r.Source != "local-validation" || r.QueriedAt == "" || r.QueryError == "" {
			t.Fatalf("unsupported route lacks evidence: %+v", r)
		}
	}
}

func TestInternationalizedTLDsRouteToRDAP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Exercise route selection without contacting a registry.
	for _, domain := range []string{"example.公司", "example.xn--55qx5d", "example.みんな"} {
		for _, mode := range []string{constant.WhoisQuery, constant.MixedQuery} {
			info, err := lookup(ctx, domain, mode)
			if info.LookupType != constant.LookupTypeRDAP || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s (%s) did not select RDAP: %+v, %v", domain, mode, info, err)
			}
		}
	}
}

func TestCustomRDAPProviderPreservesExplicitFreeMarker(t *testing.T) {
	info := lookupinfo.DomainInfo{LookupType: "rdap", Source: "custom:rdap", CustomizedResult: constant.DomainRegisterStatusFree}
	r := Result("example.com", info, nil)
	if r.Status != "not_found" || r.RegisterStatus != "NotFound" {
		t.Fatalf("provider's explicit absence was lost: %+v", r)
	}
}

func TestDelegatedAcademicUKDoesNotUseNominetAbsence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // A local coverage decision must not require any network request.
	for _, domain := range []string{"ox.ac.uk", "google.ac.uk", "missing-test.ac.uk"} {
		info, err := Whois(ctx, domain, "uk", false)
		r := Result(domain, info, err)
		if !errors.Is(err, lookuperror.ErrorNotSupportedTld) || r.Status != "unknown" || r.Source != "local-validation" {
			t.Fatalf("delegated namespace incorrectly classified: %+v %v", r, err)
		}
	}
}

func TestUnconfiguredProxyReturnsLocalEvidence(t *testing.T) {
	for _, domain := range []string{"example.cn", "example.com"} {
		r := Query(context.Background(), domain, constant.WhoisQueryWithProxy, 1, 0)
		if r.Source != "local-validation" || r.Status != "error" || r.QueryError != lookuperror.ErrorProxyNotConfigured.Error() {
			t.Fatalf("unexpected proxy result for %s: %+v", domain, r)
		}
	}
}

func TestVerifiedRDAPRoutes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, mode := range []string{constant.WhoisQuery, constant.MixedQuery} {
		for domain, want := range map[string]string{"nic.as": "rdap", "www.google.ly": "rdap", "example.cat": "whois", "example.nl": "rdap"} {
			info, err := lookup(ctx, domain, mode)
			if info.LookupType != want || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s %s: %s %v", domain, mode, info.LookupType, err)
			}
		}
	}
}

func TestCustomTimeoutStagesAndRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		switch r.URL.Query().Get("domain") {
		case "slow.com":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		case "bad.com":
			w.WriteHeader(400)
			return
		case "busy.com", "limited.com":
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				if r.URL.Query().Get("domain") == "busy.com" {
					w.WriteHeader(503)
				} else {
					w.WriteHeader(429)
				}
				fmt.Fprint(w, "busy")
				return
			}
		}
		fmt.Fprint(w, "TAKEN")
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", "fixture")
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("x", 32))
	load := func(apis string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("whoisTimeout: 1\nwhoisApis: "+apis+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := config.Load(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { load("[]") })
	load(fmt.Sprintf("[{apiName: fixture, apiUrl: '%s/?domain={domain}&key=private', freeText: [FREE], takenText: [TAKEN], concurrencyLimit: 15}, {apiName: invalid, apiUrl: '%s/?domain=fixed.com', freeText: [FREE], takenText: [TAKEN], concurrencyLimit: 1}]", srv.URL, srv.URL))
	bad := Query(context.Background(), "example.com", "invalid", 3, 0)
	if calls.Load() != 0 || bad.Status != "error" || !strings.Contains(bad.QueryError, "{domain}") {
		t.Fatalf("bad template %+v", bad)
	}
	for _, tc := range []struct {
		domain           string
		timeout, retries int
		status, code     string
		want             int32
	}{
		{"busy.com", 1, 1, "timeout", "retry_budget_exhausted", 1},
		{"busy.com", 5, 1, "registered", "", 2},
		{"limited.com", 5, 1, "registered", "", 2},
		{"bad.com", 5, 1, "error", "", 1},
		{"slow.com", 4, 0, "timeout", "upstream_timeout", 1},
		{"busy.com", 4, 0, "error", "upstream_unavailable", 1},
		{"limited.com", 3, 0, "error", "rate_limited", 1},
	} {
		calls.Store(0)
		got := Query(context.Background(), tc.domain, "fixture", tc.timeout, tc.retries)
		if got.Status != tc.status || got.ErrorCode != tc.code || calls.Load() != tc.want || strings.Contains(got.QueryError, "private") || (got.Status != "registered" && got.RawResponse != "") {
			t.Fatalf("%s calls %d: %+v", tc.domain, calls.Load(), got)
		}
	}
	deadline, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	// Set an explicit cooldown so this assertion is independent of elapsed test time.
	network.RetryAfter("custom", strings.TrimPrefix(srv.URL, "http://"), "2")
	calls.Store(0)
	got := Query(deadline, "query.com", "fixture", 4, 1)
	if got.Status != "timeout" || got.ErrorCode != "queue_timeout" || calls.Load() != 0 {
		t.Fatalf("queue %+v calls %d", got, calls.Load())
	}
}

func TestRegistrarOnlyFromPositiveResult(t *testing.T) {
	for _, kind := range []string{constant.LookupTypeWhois, constant.LookupTypeRDAP} {
		info := lookupinfo.DomainInfo{LookupType: kind, Registrar: "Registrar Co."}
		if got := Result("example.com", info, nil); got.Registrar != info.Registrar {
			t.Fatalf("%+v", got)
		}
		if got := Result("example.com", info, lookuperror.ErrorParseWhoisResponse); got.Registrar != "" || got.ErrorCode != "parse_failed" {
			t.Fatalf("%+v", got)
		}
	}
}
