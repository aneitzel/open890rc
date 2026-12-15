package cat

import (
	"fmt"
	"strconv"
	"strings"
)

// Frequency Marker list (FM1-FM4, Kenwood PC Command Reference, operator-provided
// screenshot 2026-12-14) -- up to 50 frequencies the radio itself stores and recalls,
// shown on its own bandscope as markers. Distinct from BS7 (which only toggles whether
// the CURRENT rx/tx frequency gets a marker, not a stored list) and from this project's
// own memory channels (M1.../MR, unrelated radio feature).

// EncodeMarkerRegister builds "FM1<11-digit Hz>" (Set 2: register a specific frequency).
// Set 1 ("FM1" with no parameter, registers the CURRENT rx frequency) is not used here --
// the browser always sends an explicit frequency instead, which covers both cases.
func EncodeMarkerRegister(hz int) (string, error) {
	if hz < 0 || hz > 99999999999 {
		return "", fmt.Errorf("cat: marker frequency out of range: %d", hz)
	}
	return fmt.Sprintf("FM1%011d", hz), nil
}

// ParseMarkerCount parses an "FM2"-prefixed reply into the total registered count (0-50).
func ParseMarkerCount(msg string) (int, error) {
	if !strings.HasPrefix(msg, "FM2") || len(msg) != 5 {
		return 0, fmt.Errorf("cat: not an FM2 reply: %q", msg)
	}
	n, err := strconv.Atoi(msg[3:5])
	if err != nil {
		return 0, fmt.Errorf("cat: bad FM2 reply: %q", msg)
	}
	return n, nil
}

// EncodeMarkerReadQuery builds "FM3<2-digit list#>" (01-50, position in the list, not a
// number shown on the radio itself).
func EncodeMarkerReadQuery(listNum int) (string, error) {
	if listNum < 1 || listNum > 50 {
		return "", fmt.Errorf("cat: marker list number out of range: %d", listNum)
	}
	return fmt.Sprintf("FM3%02d", listNum), nil
}

// ParseMarkerRead parses an "FM3"-prefixed reply into (listNum, hz). hz==0 means that
// slot is past the registered count (the radio fills unused slots with all-zero).
func ParseMarkerRead(msg string) (listNum int, hz int, err error) {
	if !strings.HasPrefix(msg, "FM3") || len(msg) != 16 {
		return 0, 0, fmt.Errorf("cat: not an FM3 reply: %q", msg)
	}
	listNum, err = strconv.Atoi(msg[3:5])
	if err != nil {
		return 0, 0, fmt.Errorf("cat: bad FM3 reply (list#): %q", msg)
	}
	hz, err = strconv.Atoi(msg[5:16])
	if err != nil {
		return 0, 0, fmt.Errorf("cat: bad FM3 reply (freq): %q", msg)
	}
	return listNum, hz, nil
}

// EncodeMarkerDeleteAll builds "FM4" (Set 1: delete every registered marker).
func EncodeMarkerDeleteAll() string { return "FM4" }

// EncodeMarkerDeleteByNumber builds "FM4<2-digit list#>" (Set 2: delete one by position).
func EncodeMarkerDeleteByNumber(listNum int) (string, error) {
	if listNum < 1 || listNum > 50 {
		return "", fmt.Errorf("cat: marker list number out of range: %d", listNum)
	}
	return fmt.Sprintf("FM4%02d", listNum), nil
}
