package ft8dec

import (
	"math"
	"regexp"
	"strings"
)

var gridRe = regexp.MustCompile(`^[A-R]{2}[0-9]{2}$`)

// locatorCenter returns the middle of a Maidenhead square (4 or 6 characters) as latitude and longitude in degrees.
func locatorCenter(loc string) (lat, lon float64, ok bool) {
	loc = strings.TrimSpace(loc)
	if len(loc) != 4 && len(loc) != 6 {
		return 0, 0, false
	}
	u := strings.ToUpper(loc)
	if u[0] < 'A' || u[0] > 'R' || u[1] < 'A' || u[1] > 'R' || u[2] < '0' || u[2] > '9' || u[3] < '0' || u[3] > '9' {
		return 0, 0, false
	}
	lon = float64(u[0]-'A')*20 - 180 + float64(u[2]-'0')*2
	lat = float64(u[1]-'A')*10 - 90 + float64(u[3]-'0')
	if len(u) == 6 {
		if u[4] < 'A' || u[4] > 'X' || u[5] < 'A' || u[5] > 'X' {
			return 0, 0, false
		}
		lon += float64(u[4]-'A')*5.0/60 + 2.5/60
		lat += float64(u[5]-'A')*2.5/60 + 1.25/60
	} else {
		lon += 1
		lat += 0.5
	}
	return lat, lon, true
}

// greatCircle returns the great circle distance in km and the initial bearing in degrees (0-359) between two points.
func greatCircle(la1, lo1, la2, lo2 float64) (km, bearing int) {
	const rad = math.Pi / 180
	p1, p2, dl := la1*rad, la2*rad, (lo2-lo1)*rad
	a := math.Sin((p2-p1)/2)*math.Sin((p2-p1)/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	d := 2 * 6371.0 * math.Asin(math.Min(1, math.Sqrt(a)))
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	b := math.Mod(math.Atan2(y, x)/rad+360, 360)
	return int(math.Round(d)), int(math.Round(b)) % 360
}

// distance returns the great circle distance in km and the initial bearing in degrees (0-359) from one locator to another.
func distance(from, to string) (km, bearing int, ok bool) {
	la1, lo1, ok1 := locatorCenter(from)
	la2, lo2, ok2 := locatorCenter(to)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	km, bearing = greatCircle(la1, lo1, la2, lo2)
	return km, bearing, true
}

// DistanceKm is distance() without the bearing, for the FT8 LOG window's own km column
// (Nutzer-Wunsch 2026-12-27, "LOG button öffnet das LOG zum ansehen", ported from open705's
// identically-named function) -- each logged contact carries the locator actually exchanged,
// a finer-grained distance than DistanceToCall's whole-country approximation above.
func DistanceKm(from, to string) (km int, ok bool) {
	km, _, ok = distance(from, to)
	return km, ok
}

// DistanceToCall returns the great circle distance in km from the own locator to a call
// sign's DXCC country reference point (see CountryLatLon) -- used for DX cluster spots,
// which carry no locator of their own, only a call sign. Coarser than distance() above
// (whole-country accuracy, not a 4/6-character square), ok is false when either the own
// locator or the call sign's country/coordinates are unknown.
func DistanceToCall(ownLocator, call string) (km int, ok bool) {
	la1, lo1, ok1 := locatorCenter(ownLocator)
	la2, lo2, ok2 := CountryLatLon(call)
	if !ok1 || !ok2 {
		return 0, false
	}
	km, _ = greatCircle(la1, lo1, la2, lo2)
	return km, true
}

// sender finds who sent a message and the locator it carries. A standard message reads "<to> <from> <grid|report>" and a CQ
// "CQ [DX|region] <from> <grid>": the sender stands in front of the locator, without one it is the second word. "RR73" looks like
// a locator but is none.
func sender(text string) (call, grid string) {
	w := strings.Fields(text)
	for i := 1; i < len(w); i++ {
		if gridRe.MatchString(w[i]) && w[i] != "RR73" {
			return strings.Trim(w[i-1], "<>"), w[i]
		}
	}
	// Nutzer-Report 2026-12-28 ("HB10GBT, ich klicke auf Antworten aber die App reagiert nicht
	// darauf"): a CQ with no locator at all ("CQ HB10GBT", or with a DX/region word in between
	// like "CQ DX HB10GBT"/"CQ POTA HB10GBT") always ends in the caller's own sign, since a CQ
	// never carries a report/RR73 after it -- the old code excluded EVERY CQ from the fallback
	// below (to avoid misreading that DX/region word as the call via a fixed w[1]), but that
	// left a bare, locator-less CQ with no call at all, which is why "Antworten" on it silently
	// did nothing (window.hamrcFt8Reply's own `!l.call` guard, ft8tx.js).
	if len(w) >= 2 && w[0] == "CQ" {
		return strings.Trim(w[len(w)-1], "<>"), ""
	}
	if len(w) >= 2 && w[0] != "CQ" {
		return strings.Trim(w[1], "<>"), ""
	}
	return "", ""
}
