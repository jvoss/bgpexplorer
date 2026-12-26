// Package communities explains BGP communities. It reads the text format of the
// NLNOG looking glass: a pattern, a comma, and what it means.
//
//	65500:100       this community
//	65500:0-100     a range
//	65500:x0        x stands for one digit
//	65500:nnn       nnn stands for any number
//
// $0, $1 and so on in the text stand for what the wildcards matched.
package communities

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxEntries = 200_000
	maxText    = 300
)

// Entry explains one community, or a pattern of them.
type Entry struct {
	Pattern string `json:"pattern"`
	Text    string `json:"text"`
}

var (
	shape   = regexp.MustCompile(`^[0-9x]+(?::(?:n+|[0-9x]+(?:-[0-9]+)?)){1,2}$`)
	anyASN  = strings.NewReplacer("<ASN>", "nnn", "<asn>", "nnn")
	numbers = regexp.MustCompile(`n+|x|\d+-\d+`)
)

// Check reports whether a pattern can be understood.
func Check(pattern string) error {
	if pattern == "" || len(pattern) > 60 || !shape.MatchString(strings.Replace(pattern, "nnn:", "0:", 1)) {
		return errors.New("use the form 65500:100, 65500:1:200, 65500:0-100, 65500:x0 or 65500:nnn")
	}
	return nil
}

// Parse reads one list, or a compressed archive of them. What is not a
// community is skipped, because the lists are written by hand.
func Parse(r io.Reader) ([]Entry, error) {
	b := bufio.NewReader(r)
	head, _ := b.Peek(2)
	var out []Entry
	var err error
	if string(head) == "\x1f\x8b" {
		out, err = archive(b)
	} else {
		out, err = lines(b, nil)
	}
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("there is no community in it")
	}
	return out, nil
}

func archive(r io.Reader) ([]Entry, error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	t := tar.NewReader(io.LimitReader(z, 256<<20))
	var out []Entry
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		if name := path.Base(h.Name); h.Typeflag != tar.TypeReg || !strings.HasPrefix(name, "as") || path.Ext(name) != ".txt" {
			continue
		}
		if out, err = lines(t, out); err != nil {
			return nil, err
		}
	}
}

func lines(r io.Reader, out []Entry) ([]Entry, error) {
	s := bufio.NewScanner(r)
	for s.Scan() {
		p, text, ok := strings.Cut(strings.TrimSpace(s.Text()), ",")
		p, text = anyASN.Replace(strings.TrimSpace(p)), strings.TrimSpace(strings.ToValidUTF8(text, ""))
		if !ok || text == "" || Check(p) != nil {
			continue
		}
		if r := []rune(text); len(r) > maxText {
			text = string(r[:maxText])
		}
		if out = append(out, Entry{p, text}); len(out) > maxEntries {
			return nil, errors.New("the list is too long")
		}
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("read list: %w", err)
	}
	return out, nil
}

type rule struct {
	re   *regexp.Regexp
	from []span // Bounds of the groups that are ranges.
	Entry
}

type span struct {
	group     int
	low, high uint64
}

// Index finds the meaning of communities. It is safe for concurrent use.
type Index struct {
	exact map[string]string
	// Patterns by their first number. Those that fit any network are under "".
	rules map[string][]rule
}

// wellKnown is what the standards say, by the names that routes carry.
var wellKnown = []Entry{
	{"no-export", "Must not leave this AS or confederation"},
	{"no-advertise", "Must not be advertised to any peer"},
	{"no-export-subconfed", "Must not leave this member AS"},
	{"no-peer", "Should not be advertised to bilateral peers"},
	{"blackhole", "Asks neighbors to discard the traffic"},
	{"graceful-shutdown", "The path is about to go away, prefer others"},
	{"llgr-stale", "Kept beyond a restart, the path may be outdated"},
	{"no-llgr", "Must not be kept beyond a restart"},
}

// NewIndex builds an index. An earlier list goes before a later one, and all of
// them before the standards.
func NewIndex(sets ...[]Entry) *Index {
	x := &Index{exact: map[string]string{}, rules: map[string][]rule{}}
	for _, e := range wellKnown {
		x.exact[e.Pattern] = e.Text // Nothing in a list has such a name.
	}
	for _, set := range sets {
		var own []rule
		for _, e := range set {
			if !numbers.MatchString(e.Pattern) {
				if _, taken := x.exact[e.Pattern]; !taken {
					x.exact[e.Pattern] = e.Text
				}
				continue
			}
			own = append(own, compile(e))
		}
		// Within one list, the pattern with the fewest wildcards says the most.
		slices.SortStableFunc(own, func(a, b rule) int { return vague(a.Pattern) - vague(b.Pattern) })
		for _, r := range own {
			k := key(r.Pattern)
			x.rules[k] = append(x.rules[k], r)
		}
	}
	return x
}

func vague(p string) int {
	n := strings.Count(p, "x")
	if strings.Contains(p, "-") {
		n += 2
	}
	return n + 3*strings.Count(p, "n")
}

func key(c string) string {
	first, _, _ := strings.Cut(c, ":")
	if strings.ContainsAny(first, "nx") {
		return ""
	}
	return first
}

func compile(e Entry) rule {
	r := rule{Entry: e}
	var b strings.Builder
	b.WriteByte('^')
	at, group := 0, 0
	for _, m := range numbers.FindAllStringIndex(e.Pattern, -1) {
		b.WriteString(regexp.QuoteMeta(e.Pattern[at:m[0]]))
		w := e.Pattern[m[0]:m[1]]
		group++
		switch {
		case w == "x":
			b.WriteString(`(\d)`)
		case w[0] == 'n':
			b.WriteString(`(\d+)`)
		default:
			b.WriteString(`(\d+)`)
			lo, hi, _ := strings.Cut(w, "-")
			low, _ := strconv.ParseUint(lo, 10, 64)
			high, _ := strconv.ParseUint(hi, 10, 64)
			r.from = append(r.from, span{group, low, high})
		}
		at = m[1]
	}
	b.WriteString(regexp.QuoteMeta(e.Pattern[at:]) + "$")
	r.re = regexp.MustCompile(b.String()) // Everything else is quoted.
	return r
}

func (r *rule) match(c string) (string, bool) {
	m := r.re.FindStringSubmatch(c)
	if m == nil {
		return "", false
	}
	for _, s := range r.from {
		if n, err := strconv.ParseUint(m[s.group], 10, 64); err != nil || n < s.low || n > s.high {
			return "", false
		}
	}
	text := r.Text
	for i := len(m) - 1; i > 0; i-- {
		text = strings.ReplaceAll(text, "$"+strconv.Itoa(i-1), m[i])
	}
	return text, true
}

// Find explains a community, or returns nothing.
func (x *Index) Find(c string) string {
	if t, ok := x.exact[c]; ok {
		return t
	}
	for _, k := range []string{key(c), ""} {
		for i := range x.rules[k] {
			if t, ok := x.rules[k][i].match(c); ok {
				return t
			}
		}
	}
	return ""
}
