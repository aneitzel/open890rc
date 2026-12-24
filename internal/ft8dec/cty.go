package ft8dec

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// cty.dat: the Amateur Radio Country Files of Jim Reisert AD1C (MIT licence, see CTY-COPYRIGHT.txt). It maps call sign prefixes to
// DXCC countries ("entities"). Baked in at compile time (go:embed), so ReloadCountryData below can only ever replace the in-memory
// lookup tables for the running process -- there is no "new cty.dat on disk" to embed instead, a restart always goes back to this one.
//
//go:embed cty.dat
var ctyData string

// EmbeddedCtyDate is this file's own last-changed date (git log -1 --format=%ad -- cty.dat, at
// the time it was last replaced from country-files.com), hand-updated whenever cty.dat itself
// is -- go:embed only keeps the bytes, not the source file's mtime, so there is no way to read
// this back from the embedded data itself. Shown in the FT8 settings window next to "Länder-DB"
// when the embedded default (not an uploaded cty.dat) is in effect (Nutzer-Wunsch 2026-12-24:
// "Build-Datum der mitgelieferten cty.dat").
const EmbeddedCtyDate = "30.11.2026"

var (
	// ctyMu guards all four of the fields below: ctyLoaded (so the embedded
	// default is parsed once, lazily, the first time it's actually needed)
	// and the lookup tables themselves, which ReloadCountryData can replace
	// at any time from a different goroutine (the web UI's country-DB
	// upload) while callCountry keeps reading them from decode goroutines.
	ctyMu        sync.RWMutex
	ctyLoaded    bool
	ctyPrefix    map[string]string // prefix -> country
	ctyExact     map[string]string // whole call sign ("=CALL" entries) -> country
	ctyMaxLen    int
	ctyLatLon    map[string]ctyPoint // country -> its cty.dat reference point (square-middle accuracy, see CountryLatLon)
	ctyContinent map[string]string   // country -> continent code (EU/NA/SA/AS/OC/AF/AN), cty.dat's own 4th header field
)

// ctyPoint is one country's reference coordinate from cty.dat's header line, in standard
// signed degrees (East/North positive) -- cty.dat itself stores longitude as degrees WEST
// of Greenwich, the opposite sign convention, negated once here so callers never have to
// remember that quirk.
type ctyPoint struct{ Lat, Lon float64 }

var ctyOverride = regexp.MustCompile(`[\(\[<\{~].*$`) // (CQ) [ITU] <lat/lon> {continent} ~time~ after a prefix

// parseCty reads one cty.dat-formatted string into fresh lookup tables (used
// both for the embedded default and for a freshly uploaded replacement).
func parseCty(data string) (prefix, exact map[string]string, maxLen int, latLon map[string]ctyPoint, continent map[string]string) {
	prefix, exact = map[string]string{}, map[string]string{}
	latLon = map[string]ctyPoint{}
	continent = map[string]string{}
	var country string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' { // "Country: cq: itu: cont: lat: lon: tz: primary prefix:"
			fields := strings.Split(line, ":")
			if len(fields[0]) == 0 {
				continue
			}
			country = strings.TrimSpace(fields[0])
			// fields[3] is the continent code (EU/NA/SA/AS/OC/AF/AN).
			if len(fields) > 3 {
				if c := strings.TrimSpace(fields[3]); c != "" {
					continent[country] = c
				}
			}
			// fields[4]/[5] are latitude/longitude when present; cty.dat gives
			// longitude as degrees WEST of Greenwich, negated below to the usual
			// East-positive convention (see ctyPoint's doc comment).
			if len(fields) > 5 {
				lat, latErr := strconv.ParseFloat(strings.TrimSpace(fields[4]), 64)
				lon, lonErr := strconv.ParseFloat(strings.TrimSpace(fields[5]), 64)
				if latErr == nil && lonErr == nil {
					latLon[country] = ctyPoint{Lat: lat, Lon: -lon}
				}
			}
			continue
		}
		for _, p := range strings.Split(strings.TrimSuffix(strings.TrimSpace(line), ";"), ",") {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			isExact := strings.HasPrefix(p, "=")
			p = strings.ToUpper(ctyOverride.ReplaceAllString(strings.TrimPrefix(p, "="), ""))
			if p == "" {
				continue
			}
			if isExact {
				exact[p] = country
				continue
			}
			prefix[p] = country
			if len(p) > maxLen {
				maxLen = len(p)
			}
		}
	}
	return
}

// ensureCtyLoaded parses the embedded default the first time it's actually
// needed (unchanged from the original sync.Once behaviour) -- skipped
// entirely once ReloadCountryData has run, which sets ctyLoaded itself.
func ensureCtyLoaded() {
	ctyMu.RLock()
	loaded := ctyLoaded
	ctyMu.RUnlock()
	if loaded {
		return
	}
	ctyMu.Lock()
	defer ctyMu.Unlock()
	if ctyLoaded { // lost a race to load it, the winner already did
		return
	}
	ctyPrefix, ctyExact, ctyMaxLen, ctyLatLon, ctyContinent = parseCty(ctyData)
	ctyLoaded = true
}

// ReloadCountryData replaces the country lookup tables from newData (the
// same format as cty.dat, e.g. a freshly downloaded file from
// country-files.com) for as long as this process keeps running -- used by
// the web UI's country-DB import. Returns the number of entries parsed, or
// an error if the file looks empty/unusable (nothing is replaced in that
// case).
func ReloadCountryData(newData string) (int, error) {
	prefix, exact, maxLen, latLon, continent := parseCty(newData)
	if len(prefix) == 0 && len(exact) == 0 {
		return 0, fmt.Errorf("no country entries found in the uploaded file")
	}
	ctyMu.Lock()
	ctyPrefix, ctyExact, ctyMaxLen, ctyLatLon, ctyContinent = prefix, exact, maxLen, latLon, continent
	ctyLoaded = true
	ctyMu.Unlock()
	return len(prefix) + len(exact), nil
}

// Suffixes after a slash that say something about the operation, not about the country.
var plainSuffix = map[string]bool{"P": true, "M": true, "MM": true, "AM": true, "QRP": true, "A": true, "B": true, "R": true, "LH": true, "T": true}

// CallCountry is callCountry exported for callers outside this package (e.g. the DX cluster
// spot feed's own country column, independent of the FT8 decoder's own use of callCountry).
func CallCountry(call string) string { return callCountry(call) }

// CallContinent returns a call sign's DXCC country's continent code (EU/NA/SA/AS/OC/AF/AN, cty.dat's
// own codes), or "" when the country (or its continent) is unknown. For the DX cluster spot
// feed's continent filter (Nutzer-Wunsch 2026-12-07).
func CallContinent(call string) string {
	country := callCountry(call)
	if country == "" {
		return ""
	}
	ctyMu.RLock()
	defer ctyMu.RUnlock()
	return ctyContinent[country]
}

// callCountry returns the country of a call sign ("" when unknown). For "PJ4/NA2AA" the shorter part in front of the slash is the
// prefix that counts, for "DL1ABC/P" the suffix is ignored.
func callCountry(call string) string {
	ensureCtyLoaded()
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
	ctyMu.RLock()
	defer ctyMu.RUnlock()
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

// CountryLatLon returns a call sign's DXCC country's reference point from
// cty.dat (square-middle accuracy at best, a whole country at worst -- there
// is no per-station location in this data, only a cty.dat used for distance
// estimates must treat this as approximate). ok is false when the call sign's
// country is unknown or the country has no coordinates in the loaded data.
func CountryLatLon(call string) (lat, lon float64, ok bool) {
	country := callCountry(call)
	if country == "" {
		return 0, 0, false
	}
	ctyMu.RLock()
	defer ctyMu.RUnlock()
	p, ok := ctyLatLon[country]
	return p.Lat, p.Lon, ok
}
