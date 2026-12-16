package money

import (
	"errors"
	"fmt"
)

// FormatCents formats an integer minor-unit amount as a decimal currency string (e.g. 1250 -> "12.50")
// using pure integer arithmetic with zero floating-point drift.
func FormatCents(cents int64) string {
	sign := ""
	if cents < 0 {
		sign = "-"
		cents = -cents
	}
	major := cents / 100
	minor := cents % 100
	return fmt.Sprintf("%s%d.%02d", sign, major, minor)
}

// SplitEqual splits totalCents evenly among count participants, distributing any remainder cents
// deterministically one cent at a time to the earliest participants.
func SplitEqual(totalCents int64, count int) ([]int64, error) {
	if totalCents <= 0 {
		return nil, errors.New("totalCents must be positive")
	}
	if count <= 0 {
		return nil, errors.New("count must be positive")
	}

	base := totalCents / int64(count)
	rem := int(totalCents % int64(count))

	shares := make([]int64, count)
	for i := 0; i < count; i++ {
		shares[i] = base
		if i < rem {
			shares[i]++
		}
	}
	return shares, nil
}
