// Package rtarget parses route targets and distinguishers as people write
// them, and returns the one form the rest of the system compares.
package rtarget

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Parse normalizes a route target or distinguisher. It accepts asplain, asdot,
// IPv4 and the "L" suffix that forces a four-octet encoding, with an optional
// "target:" (Junos) or "rt:" prefix. The result matches what the decoder
// stores for the same value on the wire.
func Parse(s string) (string, error) {
	in := s
	s = strings.TrimSpace(s)
	for _, p := range []string{"target:", "rt:"} {
		if len(s) > len(p) && strings.EqualFold(s[:len(p)], p) {
			s = s[len(p):]
		}
	}
	admin, assigned, ok := strings.Cut(s, ":")
	if !ok || strings.Contains(assigned, ":") {
		return "", fmt.Errorf("route target %q must look like 65000:100", in)
	}
	if strings.Count(admin, ".") == 3 {
		ip, err := netip.ParseAddr(admin)
		if err != nil || !ip.Is4() {
			return "", fmt.Errorf("route target %q has an invalid address", in)
		}
		return join(in, ip.String(), assigned, 16)
	}
	four := strings.HasSuffix(admin, "L") || strings.HasSuffix(admin, "l")
	if four {
		admin = admin[:len(admin)-1]
	}
	asn, err := ParseASN(admin)
	if err != nil {
		return "", fmt.Errorf("route target %q: %w", in, err)
	}
	plain := strconv.FormatUint(uint64(asn), 10)
	switch {
	case asn > 0xffff:
		return join(in, plain, assigned, 16)
	case four:
		return join(in, plain+"L", assigned, 16)
	default:
		return join(in, plain, assigned, 32)
	}
}

func join(in, admin, assigned string, bits int) (string, error) {
	n, err := strconv.ParseUint(assigned, 10, bits)
	if err != nil {
		return "", fmt.Errorf("route target %q: the number after the colon must fit %d bits", in, bits)
	}
	return admin + ":" + strconv.FormatUint(n, 10), nil
}

// ParseASN reads an ASN in asplain or asdot, with or without an "AS" prefix.
func ParseASN(s string) (uint32, error) {
	s = strings.TrimSpace(s)
	if len(s) > 2 && strings.EqualFold(s[:2], "as") {
		s = s[2:]
	}
	if hi, lo, ok := strings.Cut(s, "."); ok {
		h, err1 := strconv.ParseUint(hi, 10, 16)
		l, err2 := strconv.ParseUint(lo, 10, 16)
		if err1 != nil || err2 != nil {
			return 0, fmt.Errorf("invalid AS number %q", s)
		}
		return uint32(h<<16 | l), nil //nolint:gosec // both halves are 16 bits
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid AS number %q", s)
	}
	return uint32(n), nil
}
