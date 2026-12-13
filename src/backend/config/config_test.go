package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedConfigFiles(t *testing.T) {
	original, originalPath := GetConfig(), configFile
	t.Cleanup(func() { mu.Lock(); config, configFile = original, originalPath; mu.Unlock() })
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", strings.Repeat("a", 12))
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("b", 32))
	for _, path := range []string{"../config.yaml", "../../../deploy/backend/config.yaml"} {
		t.Run(path, func(t *testing.T) {
			if err := Load(path); err != nil {
				t.Fatal(err)
			}
			c := GetConfig()
			if c.WebCheckConcurrencyLimit != 15 || c.DnsConcurrency != 15 || c.WhoisConcurrency != 15 {
				t.Error("shipped config overrides the documented concurrency defaults")
			}
			if c.SocketProxyHost != "" || len(c.RegisterApis) != 0 || len(c.WhoisApis) != 0 {
				t.Error("fresh installation should have no third-party provider configured")
			}
		})
	}
}

func TestSafeConfigRoundTrip(t *testing.T) {
	original, originalPath := GetConfig(), configFile
	t.Cleanup(func() { mu.Lock(); config, configFile = original, originalPath; mu.Unlock() })
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("logLevel: Error\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", "fixture-password-strong")
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("fixture!", 8))
	if err := Load(path); err != nil {
		t.Fatal(err)
	}
	c := GetConfig()
	c.SocketProxyPassword = "quote: #\n'你好"
	c.WhoisApis = []WhoisApi{{ApiName: "fixture", ApiUrl: "https://example.com/?domain={domain}&key=a%23b", FreeText: []string{"missing"}, TakenText: []string{"exists"}, ConcurrencyLimit: 1}}
	if err := UpdateConfig(c); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), c.AuthPassword) || strings.Contains(string(raw), c.JwtSecretKey) {
		t.Fatal("environment secret persisted")
	}
	if err := Load(path); err != nil || GetConfig().SocketProxyPassword != c.SocketProxyPassword {
		t.Fatal("YAML round trip", err)
	}
	c.JwtSecretKey = strings.Repeat("different", 6)
	if UpdateConfig(c) == nil {
		t.Fatal("environment credential unexpectedly editable")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("invalid update changed file")
	}
	c = GetConfig()
	c.WhoisApis[0].FreeText = []string{""}
	if Validate(c) == nil {
		t.Fatal("empty matching rule accepted")
	}
	c = GetConfig()
	public := PublicSettings()
	secretsMap, ok := public["secrets"].(map[string]interface{})
	if !ok {
		t.Fatal("missing secrets metadata")
	}
	if userMeta, ok := secretsMap["authUsername"].(map[string]bool); !ok || !userMeta["managed"] {
		t.Fatalf("expected authUsername managed metadata, got %+v", secretsMap["authUsername"])
	}
	if pw := secretsMap["authPassword"].(map[string]bool); pw["managed"] || !pw["configured"] {
		t.Fatal("an environment seed prevented Web password changes")
	}
	encoded, _ := json.Marshal(public)
	for _, secret := range []string{c.AuthPassword, c.JwtSecretKey, c.SocketProxyPassword, c.WhoisApis[0].ApiUrl} {
		if secret != "" && strings.Contains(string(encoded), secret) {
			t.Fatal("public settings expose a secret")
		}
	}
	var incoming Config
	json.Unmarshal(encoded, &incoming)
	if e := UpdateConfig(incoming, map[string]string{}); e != nil {
		t.Fatal("redacted settings could not round trip", e)
	}
	kept := GetConfig()
	if kept.AuthPassword != c.AuthPassword || kept.JwtSecretKey != c.JwtSecretKey || kept.SocketProxyPassword != c.SocketProxyPassword || kept.WhoisApis[0].ApiUrl != c.WhoisApis[0].ApiUrl {
		t.Fatal("keep lost a secret")
	}
	if e := UpdateConfig(incoming, map[string]string{"socketProxyPassword": "clear"}); e != nil || GetConfig().SocketProxyPassword != "" {
		t.Fatal("explicit clear failed", e)
	}
	copy := GetConfig()
	copy.WhoisApis[0].FreeText[0] = "mutated"
	if GetConfig().WhoisApis[0].FreeText[0] == "mutated" {
		t.Fatal("configuration snapshot aliases live data")
	}
}

func TestPasswordSourcesWithoutEnvironmentSeed(t *testing.T) {
	original, originalPath := GetConfig(), configFile
	t.Cleanup(func() { mu.Lock(); config, configFile = original, originalPath; mu.Unlock() })
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", "")
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("b", 32))
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, tc := range []struct {
		yaml string
		ok   bool
	}{
		{"authPassword: native-legacy-password", true},
		{"authPassword: 123456", false},
		{"authPassword: '   '", false},
		{"logLevel: Info", false},
		{"authPassword: native-legacy-password\nauthPasswordHash: damaged", false},
	} {
		if err := os.WriteFile(path, []byte(tc.yaml), 0600); err != nil {
			t.Fatal(err)
		}
		if err := Load(path); (err == nil) != tc.ok {
			t.Fatalf("unexpected credential source accepted=%t", err == nil)
		}
		if tc.ok && !GetConfig().MatchesPassword("native-legacy-password") {
			t.Fatal("upgrade lost native configuration password")
		}
	}
}

func TestRoutingSuffixesUseASCIIOnLoadAndSave(t *testing.T) {
	original, originalPath := GetConfig(), configFile
	t.Cleanup(func() { mu.Lock(); config, configFile = original, originalPath; mu.Unlock() })
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", strings.Repeat("a", 12))
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("b", 32))
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("globalProxyTlds: [.公司.]\nmixedProxyTlds: [XN--55QX5D]\nmixedDnsTlds: [co.uk]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Load(path); err != nil {
		t.Fatal(err)
	}
	c := GetConfig()
	if c.GlobalProxyTlds[0] != "xn--55qx5d" || c.MixedProxyTlds[0] != "xn--55qx5d" || c.MixedDnsTlds[0] != "co.uk" {
		t.Fatal("startup rules do not match canonical lookup suffixes")
	}
	c.MixedDnsTlds = []string{"公司"}
	if err := UpdateConfig(c); err != nil || GetConfig().MixedDnsTlds[0] != "xn--55qx5d" {
		t.Fatal("saved DNS routing rule does not match the lookup suffix", err)
	}
}

func TestProxyValidationAndNormalization(t *testing.T) {
	if got := NormalizeProxyHost("  socks5h://brd.superproxy.io/  "); got != "brd.superproxy.io" {
		t.Fatalf("unexpected normalized host: %q", got)
	}
	if err := ValidateProxy(Config{SocketProxyHost: "http://brd.superproxy.io", SocketProxyPort: 44445}); err == nil {
		t.Fatal("accepted http:// prefix for SOCKS5 proxy")
	}
	if err := ValidateProxy(Config{SocketProxyHost: "brd.superproxy.io", SocketProxyPort: 0}); err == nil {
		t.Fatal("accepted missing port when proxy host is set")
	}
	if err := ValidateProxy(Config{SocketProxyHost: "brd.superproxy.io", SocketProxyPort: 22228, SocketProxyAuth: true}); err == nil {
		t.Fatal("accepted auth without username")
	}
	if err := ValidateProxy(Config{SocketProxyHost: "socks5://brd.superproxy.io", SocketProxyPort: 22228, SocketProxyAuth: true, SocketProxyUser: "user"}); err != nil {
		t.Fatalf("rejected valid SOCKS5 proxy config: %v", err)
	}
}

func TestSettingsRevisionAndLegacyTemplate(t *testing.T) {
	original, originalPath := GetConfig(), configFile
	t.Cleanup(func() { mu.Lock(); config, configFile = original, originalPath; mu.Unlock() })
	t.Setenv("POWERWHOIS_ADMIN_USER", "fixture")
	t.Setenv("POWERWHOIS_ADMIN_PASSWORD", "test")
	t.Setenv("POWERWHOIS_JWT_SECRET", strings.Repeat("a", 32))
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(path, []byte(`whoisApis:
 - apiName: broken
   apiUrl: "https://example.org/fixed"
   freeText: [available]
   takenText: [taken]
   concurrencyLimit: 1
`), 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = Load(path); err != nil {
		t.Fatal(err)
	}
	c := GetConfig()
	if Validate(c) == nil {
		t.Fatal("accepted a fixed URL")
	}
	rev := PublicSettings()["revision"].(string)
	c.WhoisApis[0].ApiUrl = ""
	c.DnsRate = 7
	s, err := UpdateSettings(c, rev, nil)
	if err != nil || s["revision"] == rev || GetConfig().WhoisApis[0].ApiUrl == "" {
		t.Fatal("masked save", err)
	}
	if _, err := UpdateSettings(c, rev, nil); err != ErrSettingsChanged {
		t.Fatal("stale write", err)
	}
	c.RegisterApis = []RegisterApi{{ApiName: "bad", ApiUrl: "https://example.org/{Domain}", SuccessText: []string{"OK"}, FailText: []string{"NO"}, ConcurrencyLimit: 1}}
	if _, err := UpdateSettings(c, s["revision"].(string), nil); err == nil {
		t.Fatal("fixed registration template")
	}
}
