package rpki_test

import (
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/rpki"
)

// live is how much memory is in use, without garbage.
func live() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// generated is an export of n entries that is never in memory as a whole. Each
// part is followed by padding, which an export may have.
func generated(n int, padding string, atEnd func()) io.Reader {
	i := -1
	return &parts{next: func() string {
		i++
		switch {
		case i == 0:
			return `{"other":[{"x":[1]}`
		case i <= n:
			return `,{"y":"z"}` + padding
		case i == n+1:
			return `],"roas":[{"asn":1,"prefix":"192.0.2.0/24","maxLength":24,"ta":"ripe"}`
		case i <= 2*n+1:
			k := i - n
			return fmt.Sprintf(`,{"asn":%d,"prefix":"%d.%d.%d.0/24","maxLength":24,"ta":"ripe"}`, k, 1+k>>16, k>>8&255, k&255) + padding
		case i == 2*n+2:
			atEnd()
			return `]}`
		}
		return ""
	}}
}

type parts struct {
	next func() string
	cur  strings.Reader
}

func (p *parts) Read(b []byte) (int, error) {
	if p.cur.Len() == 0 {
		s := p.next()
		if s == "" {
			return 0, io.EOF
		}
		p.cur.Reset(s)
	}
	return p.cur.Read(b)
}

// An export has more than 100 MB. Holding it as a whole, next to the data in
// use, once took a server over its memory limit.
func TestLoadDoesNotHoldTheExport(t *testing.T) {
	const n = 10_000
	v := &rpki.Validator{}
	before, most := live(), int64(0)
	require.NoError(t, v.Load(generated(n, strings.Repeat(" ", 2000), func() { most = live() - before })))
	count, _ := v.Status()
	assert.Equal(t, n+1, count)
	assert.Less(t, most, int64(8<<20), "the export has 40 MB")
}

// While new data loads, the old stays in use, so each entry counts twice.
func TestEntriesAreSmall(t *testing.T) {
	const n = 200_000
	v := &rpki.Validator{}
	before := live()
	require.NoError(t, v.Load(generated(n, "", func() {})))
	assert.Less(t, (live()-before)/n, int64(120), "bytes for each entry")
	runtime.KeepAlive(v)
}
