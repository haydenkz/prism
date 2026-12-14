package media

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var errTimecode = errors.New("use a time like 1:30 or 0:05.5")

// ParseTimecode reads "90", "1:30", "1:30.5" or "1:02:03" as seconds.
func ParseTimecode(s string) (float64, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	parts := strings.Split(s, ":")
	if s == "" || len(parts) > 3 {
		return 0, errTimecode
	}
	total := 0.0
	for i, part := range parts {
		last := i == len(parts)-1
		var v float64
		var err error
		if last {
			v, err = strconv.ParseFloat(part, 64)
		} else {
			var n uint64
			n, err = strconv.ParseUint(part, 10, 32)
			v = float64(n)
		}
		// The leading field may exceed 59 ("90" seconds, "75:00" minutes); the rest may not.
		if err != nil || math.IsNaN(v) || v < 0 || (i > 0 && v >= 60) || v > 360000 {
			return 0, errTimecode
		}
		total = total*60 + v
	}
	return total, nil
}

// FormatTimecode renders seconds as "m:ss" or "h:mm:ss", with tenths when
// they are not zero.
func FormatTimecode(seconds float64) string {
	tenths := int64(math.Round(seconds * 10))
	whole, frac := tenths/10, tenths%10
	h, m, s := whole/3600, whole/60%60, whole%60

	var out string
	if h > 0 {
		out = fmt.Sprintf("%d:%02d:%02d", h, m, s)
	} else {
		out = fmt.Sprintf("%d:%02d", m, s)
	}
	if frac != 0 {
		out += fmt.Sprintf(".%d", frac)
	}
	return out
}
