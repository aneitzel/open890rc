package cat

import (
	"fmt"
	"strings"
)

// Transmission Output Limiter ("LP2", Kenwood PC Command Reference, screenshot
// supplied by the user 2026-12-09): a master ON/OFF for the per-mode/per-band
// power ceilings configured via "LP1" (not implemented here, not asked for).
// Set "LP2<P1>", P1: 0 = OFF, 1 = ON. Read "LP2" (no parameter). Answer
// "LP2<P1>", same shape as the set command.

// EncodeMaxPowerLimiter builds the "LP20"/"LP21" set command.
func EncodeMaxPowerLimiter(on bool) string {
	if on {
		return "LP21"
	}
	return "LP20"
}

// ParseMaxPowerLimiter parses an "LP2<P1>" answer.
func ParseMaxPowerLimiter(msg string) (bool, error) {
	if len(msg) != 4 || !strings.HasPrefix(msg, "LP2") || (msg[3] != '0' && msg[3] != '1') {
		return false, fmt.Errorf("not a transmission output limiter message: %q", msg)
	}
	return msg[3] == '1', nil
}
