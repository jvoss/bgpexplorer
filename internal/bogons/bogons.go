// Package bogons knows which address space nobody has been given, from lists
// such as Team Cymru's full bogons: one prefix on each line.
package bogons

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"sync/atomic"
)

// Set answers whether a prefix lies in unassigned space. The zero value knows
// nothing.
type Set struct {
	cur atomic.Pointer[map[netip.Prefix]bool]
}

// Load replaces the list with the content of all readers together.
func (s *Set) Load(rs ...io.Reader) error {
	m := map[netip.Prefix]bool{}
	for _, r := range rs {
		n := len(m)
		b := bufio.NewScanner(r)
		for b.Scan() {
			line, _, _ := strings.Cut(b.Text(), "#")
			if line = strings.TrimSpace(line); line == "" {
				continue
			}
			p, err := netip.ParsePrefix(line)
			if err != nil {
				return fmt.Errorf("read list: %w", err)
			}
			if p.Bits() == 0 {
				return errors.New("the list covers every address")
			}
			m[p.Masked()] = true
		}
		if err := b.Err(); err != nil {
			return fmt.Errorf("read list: %w", err)
		}
		if len(m) == n {
			return errors.New("the list is empty")
		}
	}
	s.cur.Store(&m)
	return nil
}

// Len is how many prefixes are on the list.
func (s *Set) Len() int {
	if m := s.cur.Load(); m != nil {
		return len(*m)
	}
	return 0
}

// Covering returns the entry that a prefix lies in.
func (s *Set) Covering(p netip.Prefix) (netip.Prefix, bool) {
	m := s.cur.Load()
	if m == nil || !p.IsValid() {
		return netip.Prefix{}, false
	}
	for n := p.Bits(); n > 0; n-- {
		if c := netip.PrefixFrom(p.Addr(), n).Masked(); (*m)[c] {
			return c, true
		}
	}
	return netip.Prefix{}, false
}
