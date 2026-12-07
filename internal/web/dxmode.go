package web

// dxInferModeFromFreq (Nutzer-Wunsch 2026-12-07): the DX cluster protocol carries no mode field
// at all -- the free-text comment "mode guess" tried earlier (dxInferMode, removed 2026-12-06)
// was unreliable and taken out entirely. This replaces it with a cleaner, frequency-only
// approach: ham radio band plans reserve fixed sub-segments of each band for CW, phone (SSB) and
// data modes, so the mode can usually be inferred from the frequency alone, no comment text
// needed.
//
// NOT authoritative, by nature of the data: segment boundaries differ by IARU region (1 =
// Europe/Africa, 2 = Americas, 3 = Asia-Pacific) and sometimes by licence class (worst case is
// 40m, where IARU Region 2's phone segment starts far lower, around 7.125 MHz, than Region 1's
// 7.060/7.200 MHz convention) -- there is no single freely redistributable "world band plan"
// file covering every region's variant that we're aware of (IARU publishes its own region band
// plans as PDFs, not as a structured/licensable data file). The segments below follow the IARU
// Region 1 convention (Europe/Africa, the region this project is developed in and mostly used
// from) -- a DX spot for a station physically in Region 2/3 using that region's own segments can
// come out classified as the wrong mode near a boundary. Treat the result as a reasonable guess,
// not a guarantee -- same spirit as the old free-text guess, just a more precise one.
type dxModeSegment struct {
	lowHz, highHz int
	mode          string
}

// Per-band CW/DATA/phone segments, IARU Region 1 convention. The phone segments say "LSB" or
// "USB" directly, not a generic "SSB" -- unlike the CW/phone segment BOUNDARIES (which differ by
// IARU region/licence class, see above), WHICH SIDEBAND is used at a given frequency is a
// near-universal worldwide convention, not a regional one: LSB below 10 MHz, USB at 10 MHz and
// above, with 60m as the one standard exception (channelized, USB by international convention
// despite being below 10 MHz) -- so this part is reliable enough to also drive the radio's own
// mode when a spot is clicked (Nutzer-Wunsch 2026-12-07), not just displayed. "DATA" covers the
// narrow digital sub-segments between the CW and phone segments (RTTY, PSK, FT8/FT4, etc.) --
// further splitting that into individual digital modes isn't reliable from frequency alone
// beyond the handful of well-known, narrow FT8 calling frequencies handled separately below
// (plain RTTY in particular traditionally uses the radio's own dedicated FSK mode, not LSB-D/
// USB-D, so even the sideband convention doesn't safely generalize to "DATA"). The WARC bands
// (30/17/12m) have no phone/CW distinction by licence class, just by international treaty --
// same two-way split applies. 10m and 6m use a simplified two-way CW/phone split (their own data
// sub-segments are comparatively small and not worth a separate bucket).
var dxModeSegments = []dxModeSegment{
	{1810000, 1838000, "CW"},
	{1838000, 1843000, "DATA"},
	{1843000, 2000000, "LSB"},
	{3500000, 3570000, "CW"},
	{3570000, 3600000, "DATA"},
	{3600000, 3800000, "LSB"},
	{5330500, 5406400, "USB"}, // 60m: the one standard below-10MHz exception, see comment above
	{7000000, 7040000, "CW"},
	{7040000, 7060000, "DATA"},
	{7060000, 7300000, "LSB"}, // includes the IARU Region 2 phone extension up to 7300 kHz
	{10100000, 10130000, "CW"},
	{10130000, 10150000, "DATA"},
	{14000000, 14070000, "CW"},
	{14070000, 14101000, "DATA"},
	{14101000, 14350000, "USB"},
	{18068000, 18095000, "CW"},
	{18095000, 18109000, "DATA"},
	{18109000, 18168000, "USB"},
	{21000000, 21070000, "CW"},
	{21070000, 21151000, "DATA"},
	{21151000, 21450000, "USB"},
	{24890000, 24915000, "CW"},
	{24915000, 24930000, "DATA"},
	{24930000, 24990000, "USB"},
	{28000000, 28300000, "CW"}, // includes 10m's own data sub-segment, simplified
	{28300000, 29700000, "USB"},
	{50000000, 50100000, "CW"},
	{50100000, 54000000, "USB"},
	{70000000, 70500000, "USB"},
}

// FT8 calling frequencies (WSJT-X/JTDX convention, the same ones the server's own FT8 decoder
// listens on -- see internal/ft8dec) are globally standardized, unlike the CW/phone boundary
// above, so these are checked first and override whatever broad segment they fall inside
// (always the "DATA" segment, by construction). +-1 kHz window: a cluster's reported frequency
// is rounded to the nearest 0.1/1 kHz by the spotting station, not always bang-on 14074.0 etc.
var dxFT8CallingHz = []int{1840000, 3573000, 5357000, 7074000, 10136000, 14074000, 18100000, 21074000, 24915000, 28074000, 50313000}

// dxInferModeFromFreq returns "CW"/"DATA"/"LSB"/"USB"/"FT8", or "" if hz falls outside every
// known segment (e.g. 2200m/630m, or above/below the HF ham bands entirely).
func dxInferModeFromFreq(hz int) string {
	for _, f := range dxFT8CallingHz {
		if hz >= f-1000 && hz <= f+1000 {
			return "FT8"
		}
	}
	for _, seg := range dxModeSegments {
		if hz >= seg.lowHz && hz <= seg.highHz {
			return seg.mode
		}
	}
	return ""
}
