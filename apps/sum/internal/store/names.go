package store

import (
	"strings"
	"unicode"
)

func validSpace(space string) bool {
	return space != "" && len(space) <= 128 && strings.IndexFunc(space, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) < 0
}

func ValidSpace(space string) bool { return validSpace(space) }
