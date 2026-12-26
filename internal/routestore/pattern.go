package routestore

import (
	"regexp/syntax"
	"slices"
	"strconv"
)

const (
	edge     rune = -1 // The text or a word starts or ends here.
	anything rune = -2
)

// pathNumbers returns the AS numbers that every path must hold to match a
// pattern, so that an index can find them. It only names what is certain: a
// number that could be part of a longer one, such as in "174$", is not.
func pathNumbers(pattern string) []uint32 {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	text := append(flatten(re, []rune{anything}), anything)
	var out []uint32
	for i := 1; i < len(text); i++ {
		start := i
		for isDigit(text[i]) {
			i++
		}
		if i == start || text[start-1] == anything || text[i] == anything {
			continue
		}
		if n, err := strconv.ParseUint(string(text[start:i]), 10, 32); err == nil && !slices.Contains(out, uint32(n)) {
			out = append(out, uint32(n))
		}
	}
	return out
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func flatten(re *syntax.Regexp, text []rune) []rune {
	switch re.Op {
	case syntax.OpLiteral:
		return append(text, re.Rune...)
	case syntax.OpConcat, syntax.OpCapture:
		for _, sub := range re.Sub {
			text = flatten(sub, text)
		}
		return text
	case syntax.OpEmptyMatch:
		return text
	case syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary:
		return append(text, edge)
	default:
		return append(text, anything)
	}
}
