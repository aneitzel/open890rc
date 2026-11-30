package ft8dec

import (
	_ "embed"
	"regexp"
	"strings"
	"sync"
)

// cty.dat: the Amateur Radio Country Files of Jim Reisert AD1C (MIT licence, see CTY-COPYRIGHT.txt). It maps call sign prefixes to
// DXCC countries ("entities").
//
//go:embed cty.dat
var ctyData string

var (
	ctyOnce   sync.Once
	ctyPrefix map[string]string // prefix -> country
	ctyExact  map[string]string // whole call sign ("=CALL" entries) -> country
	ctyMaxLen int
)

var ctyOverride = regexp.MustCompile(`[\(\[<\{~].*$`) // (CQ) [ITU] <lat/lon> {continent} ~time~ after a prefix

func ctyLoad() {
	ctyPrefix, ctyExact = map[string]string{}, map[string]string{}
	var country string
	for _, line := range strings.Split(ctyData, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' { // "Country: cq: itu: cont: lat: lon: tz: primary prefix:"
			if i := strings.Index(line, ":"); i > 0 {
				country = strings.TrimSpace(line[:i])
			}
			continue
		}
		for _, p := range strings.Split(strings.TrimSuffix(strings.TrimSpace(line), ";"), ",") {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			exact := strings.HasPrefix(p, "=")
			p = strings.ToUpper(ctyOverride.ReplaceAllString(strings.TrimPrefix(p, "="), ""))
			if p == "" {
				continue
			}
			if exact {
				ctyExact[p] = country
				continue
			}
			ctyPrefix[p] = country
			if len(p) > ctyMaxLen {
				ctyMaxLen = len(p)
			}
		}
	}
}

// Suffixes after a slash that say something about the operation, not about the country.
var plainSuffix = map[string]bool{"P": true, "M": true, "MM": true, "AM": true, "QRP": true, "A": true, "B": true, "R": true, "LH": true, "T": true}

// callCountry returns the country of a call sign ("" when unknown). For "PJ4/NA2AA" the shorter part in front of the slash is the
// prefix that counts, for "DL1ABC/P" the suffix is ignored.
func callCountry(call string) string {
	ctyOnce.Do(ctyLoad)
	call = strings.ToUpper(strings.Trim(strings.TrimSpace(call), "<>"))
	if call == "" || strings.Contains(call, ".") {
		return ""
	}
	parts := strings.Split(call, "/")
	var use []string
	for _, p := range parts {
		if p == "" || plainSuffix[p] || (len(p) == 1 && p[0] >= '0' && p[0] <= '9') {
			continue
		}
		use = append(use, p)
	}
	switch len(use) {
	case 0:
		return ""
	case 1:
		call = use[0]
	default:
		call = use[0]
		if len(use[1]) < len(call) {
			call = use[1]
		}
	}
	if c, ok := ctyExact[call]; ok {
		return c
	}
	for n := min(len(call), ctyMaxLen); n >= 1; n-- {
		if c, ok := ctyPrefix[call[:n]]; ok {
			return c
		}
	}
	return ""
}
