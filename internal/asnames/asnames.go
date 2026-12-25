// Package asnames reads public lists of AS names, and knows the numbers that
// stand for nobody.
package asnames

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxName = 200

// "13335 CLOUDFLARENET - Cloudflare, Inc., US", as RIPE NCC publishes it, or
// the same with AS in front, commas, tabs or bars.
var line = regexp.MustCompile(`^"?(?:AS)?(\d{1,10})"?\s*[\s,|;]\s*(.+)$`)

// ErrEmpty means that a list names nobody. It is most likely not a list.
var ErrEmpty = errors.New("no line reads like \"13335 CLOUDFLARENET\"")

// Parse reads one AS per line. Lines that say something else are skipped.
func Parse(r io.Reader) (map[uint32]string, error) {
	names := map[uint32]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		m := line.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil {
			continue
		}
		n, err := strconv.ParseUint(m[1], 10, 32)
		name := Clean(strings.Trim(m[2], `"`))
		if err != nil || n == 0 || name == "" || strings.HasPrefix(name, "-Reserved") {
			continue
		}
		names[uint32(n)] = name
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read AS names: %w", err)
	}
	if len(names) == 0 {
		return nil, ErrEmpty
	}
	return names, nil
}

// Clean drops what could confuse a terminal or a page, and limits the length.
func Clean(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	if r := []rune(name); len(r) > maxName {
		name = string(r[:maxName])
	}
	return strings.TrimSpace(name)
}

// Reserved describes numbers that no registry gives out (IANA, RFC 7607, 4893,
// 5398, 6996, 7300).
func Reserved(asn uint32) string {
	switch {
	case asn >= 64512 && asn <= 65534, asn >= 4200000000 && asn <= 4294967294:
		return "Private use"
	case asn >= 64496 && asn <= 64511, asn >= 65536 && asn <= 65551:
		return "Documentation"
	case asn == 23456:
		return "AS_TRANS"
	case asn == 0, asn == 65535, asn == 4294967295:
		return "Reserved"
	}
	return ""
}
