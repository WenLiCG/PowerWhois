package typo

import (
	"strings"

	"golang.org/x/net/idna"
	"typonamer/config"
	"typonamer/log"

	"github.com/duke-git/lancet/v2/strutil"
)

var insertedLetterAlphabetMap = map[string]string{
	"q": "12aw",
	"a": "qwzs",
	"z": "asx",
	"w": "23asqe",
	"s": "wezxad",
	"x": "sdzc",
	"e": "34sdwr",
	"d": "erxcsf",
	"c": "dfxv",
	"r": "45dfet",
	"f": "rtcvdg",
	"v": "fgcb",
	"t": "56fgry",
	"g": "tyvbfh",
	"b": "ghvn",
	"y": "67ghtu",
	"h": "yubngj",
	"n": "hjbm",
	"u": "78hjyi",
	"j": "uinmhk",
	"m": "jkn",
	"i": "89jkuo",
	"k": "iomlj",
	"o": "90klip",
	"l": "opk",
	"p": "0-lo",
	"1": "q2",
	"2": "qw13",
	"3": "we24",
	"4": "er35",
	"5": "rt46",
	"6": "ty57",
	"7": "yu68",
	"8": "ui79",
	"9": "io80",
	"0": "op9",
}

var wrongHorizontalAlphabetMap = map[string]string{
	"q": "w",
	"a": "s",
	"z": "x",
	"w": "qe",
	"s": "ad",
	"x": "zc",
	"e": "wr",
	"d": "sf",
	"c": "xv",
	"r": "et",
	"f": "dg",
	"v": "cb",
	"t": "ry",
	"g": "fh",
	"b": "vn",
	"y": "tu",
	"h": "gj",
	"n": "bm",
	"u": "yi",
	"j": "hk",
	"m": "n",
	"i": "uo",
	"k": "jl",
	"o": "ip",
	"l": "k",
	"p": "o",
	"1": "2",
	"2": "13",
	"3": "24",
	"4": "35",
	"5": "46",
	"6": "57",
	"7": "68",
	"8": "79",
	"9": "80",
	"0": "9",
}

var wrongVerticalAlphabetMap = map[string]string{
	"q": "12a",
	"a": "qwz",
	"z": "as",
	"w": "23as",
	"s": "wezx",
	"x": "sd",
	"e": "34sd",
	"d": "erxc",
	"c": "df",
	"r": "45df",
	"f": "rtcv",
	"v": "fg",
	"t": "56fg",
	"g": "tyvb",
	"b": "gh",
	"y": "67gh",
	"h": "yubn",
	"n": "hj",
	"u": "78hj",
	"j": "uinm",
	"m": "jk",
	"i": "89jk",
	"k": "iom",
	"o": "90kl",
	"l": "op",
	"p": "0-l",
	"1": "q",
	"2": "qw",
	"3": "we",
	"4": "er",
	"5": "rt",
	"6": "ty",
	"7": "yu",
	"8": "ui",
	"9": "io",
	"0": "op",
}

// Generate supplies a normalized registrable domain. Edit characters, never Punycode bytes.
type Typo struct {
	label  string
	suffix string
}

func splitDomain(domain string) (Typo, error) {
	label, suffix, _ := strings.Cut(domain, ".")
	label, err := idna.Lookup.ToUnicode(label)
	return Typo{label: label, suffix: suffix}, err
}

func (t Typo) TypeWww() []string {
	return []string{"www" + t.label + "." + t.suffix}
}

func (t Typo) TypeSkipLetter() []string {
	out := []string{}
	for i, c := range t.label {
		out = append(out, t.label[:i]+t.label[i+len(string(c)):]+"."+t.suffix)
	}
	return out
}

func (t Typo) TypeDoubleLetter() []string {
	out := []string{}
	for i, c := range t.label {
		out = append(out, t.label[:i]+string(c)+t.label[i:]+"."+t.suffix)
	}
	return out
}

func (t Typo) TypeReverseLetter() []string {
	out := []string{}
	letters := []rune(t.label)
	for i := 1; i < len(letters); i++ {
		letters[i-1], letters[i] = letters[i], letters[i-1]
		out = append(out, string(letters)+"."+t.suffix)
		letters[i-1], letters[i] = letters[i], letters[i-1]
	}
	return out
}

func (t Typo) keyVariants(keys map[string]string, insert bool) []string {
	out := []string{}
	for i, c := range t.label {
		for _, k := range keys[string(c)] {
			left, right := t.label[:i], t.label[i+len(string(c)):]+"."+t.suffix
			if insert {
				out = append(out, left+string(k)+string(c)+right, left+string(c)+string(k)+right)
			} else {
				out = append(out, left+string(k)+right)
			}
		}
	}
	return out
}

func (t Typo) TypeInsertedLetter() []string { return t.keyVariants(insertedLetterAlphabetMap, true) }
func (t Typo) TypeWrongHorizontalKey() []string {
	return t.keyVariants(wrongHorizontalAlphabetMap, false)
}
func (t Typo) TypeWrongVerticalKey() []string { return t.keyVariants(wrongVerticalAlphabetMap, false) }

func (t Typo) TypeWrongTlds(tldList []string) []string {
	domains := []string{}
	for _, suffix := range tldList {
		domains = append(domains, t.label+"."+strings.TrimPrefix(suffix, "."))
	}
	return domains
}

func (t Typo) TypeCustomizedReplace() []string {
	domains := []string{}
	for _, item := range config.GetConfig().TypoCustomizedReplaces {
		replaceItems := strutil.SplitAndTrim(item, ":")
		if len(replaceItems) != 2 || replaceItems[0] == "" {
			log.Errorf("Wrong typo customized replaces item: %s", item)
			continue
		}
		if next := strings.ReplaceAll(t.label, replaceItems[0], replaceItems[1]); next != t.label {
			domains = append(domains, next+"."+t.suffix)
		}
	}
	return domains
}
