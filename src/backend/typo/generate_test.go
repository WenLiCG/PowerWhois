package typo

import (
	"golang.org/x/net/idna"
	"slices"
	"testing"
)

func TestWrongTLDsKeepRequestedDomainLabel(t *testing.T) {
	if _, err := Generate(Request{Domain: "example.com", TLDs: []string{"other.net"}}); err == nil {
		t.Fatal("accepted a registered-domain label as part of a suffix")
	}
	got, err := Generate(Request{Domain: "example.com", TLDs: []string{".co.uk", "中国"}})
	if err != nil || len(got.Domains) != 2 || got.Domains[0] != "example.co.uk" || got.Domains[1] != "example.xn--fiqs8s" {
		t.Fatalf("valid suffixes: %+v, %v", got, err)
	}
}

func TestGeneratedVariantsExcludeTheSourceDomain(t *testing.T) {
	// Swapping "oo" reproduces google.com, and the default suffix list selects .com.
	got, err := Generate(Request{Domain: "Google.com", Types: []string{"reverseLetter"}, TLDs: []string{"com", "net"}})
	if err != nil {
		t.Fatal(err)
	}
	for kind, domains := range got.Groups {
		for _, d := range domains {
			if d == "google.com" {
				t.Fatalf("group %s contains the source domain: %v", kind, domains)
			}
		}
	}
	for _, d := range got.Domains {
		if d == "google.com" {
			t.Fatalf("candidates contain the source domain: %v", got.Domains)
		}
	}
	if len(got.Groups["wrongTlds"]) != 1 || got.Groups["wrongTlds"][0] != "google.net" || len(got.Groups["reverseLetter"]) != 4 {
		t.Fatalf("unexpected variants: %+v", got.Groups)
	}
}

func TestUnicodeVariants(t *testing.T) {
	for _, input := range []string{"例子.中国", "xn--fsqu00a.xn--fiqs8s"} {
		for kind, want := range map[string][]string{"skipLetter": {"例.中国", "子.中国"}, "reverseLetter": {"子例.中国"}, "doubleLetter": {"例例子.中国", "例子子.中国"}, "wrongHorizontalKey": {}, "www": {"www例子.中国"}} {
			got, err := Generate(Request{Domain: input, Types: []string{kind}})
			if err != nil || len(got.Domains) != len(want) {
				t.Fatalf("%s %s: %v %v", input, kind, got, err)
			}
			for _, raw := range got.Domains {
				d, e := idna.Lookup.ToUnicode(raw)
				if e != nil || !slices.Contains(want, d) {
					t.Fatalf("%s: %v", kind, d)
				}
			}
		}
	}
}
