// Package parse holds small, strict text-to-number helpers shared by server
// packages that read configuration text.
package parse

import (
	"errors"
	"strconv"
)

// PositiveUint64 parses a base-10 unsigned integer and rejects zero. It is
// used for settings whose value must be a positive number of bytes or
// microseconds; "max" or other sentinel handling belongs to the caller.
func PositiveUint64(s string) (uint64, error) {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if v == 0 {
		return 0, errors.New("must be greater than zero")
	}
	return v, nil
}
