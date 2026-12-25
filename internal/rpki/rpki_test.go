package rpki_test

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/rpki"
)

const export = `{"roas":[
 {"asn":"AS64496","prefix":"192.0.2.0/23","maxLength":24,"ta":"ripe"},
 {"asn":64497,"prefix":"192.0.2.0/24","maxLength":24},
 {"asn":0,"prefix":"198.51.100.0/24","maxLength":32},
 {"asn":64496,"prefix":"2001:db8::/32","maxLength":48}]}`

func TestValidate(t *testing.T) {
	v := &rpki.Validator{}
	st, _ := v.Validate(netip.MustParsePrefix("192.0.2.0/24"), 64496)
	assert.Equal(t, rpki.Unknown, st, "no data yet")
	require.NoError(t, v.Load(strings.NewReader(export)))
	n, at := v.Status()
	assert.Equal(t, 4, n)
	assert.False(t, at.IsZero())

	for _, c := range []struct {
		prefix string
		origin uint32
		want   rpki.State
		roas   int
	}{
		{"192.0.2.0/24", 64496, rpki.Valid, 2},
		{"192.0.2.0/24", 64497, rpki.Valid, 2},
		{"192.0.2.0/24", 64999, rpki.Invalid, 2},
		{"192.0.2.0/25", 64496, rpki.Invalid, 2},
		{"198.51.100.0/24", 0, rpki.Invalid, 1},
		{"203.0.113.0/24", 64496, rpki.NotFound, 0},
		{"2001:db8:1::/48", 64496, rpki.Valid, 1},
	} {
		st, roas := v.Validate(netip.MustParsePrefix(c.prefix), c.origin)
		assert.Equal(t, c.want, st, "%s from AS%d", c.prefix, c.origin)
		assert.Len(t, roas, c.roas)
	}
	st, _ = v.Validate(netip.Prefix{}, 1)
	assert.Equal(t, rpki.Unknown, st)
}

func TestLoadErrorsKeepOldData(t *testing.T) {
	v := &rpki.Validator{}
	require.NoError(t, v.Load(strings.NewReader(export)))
	for _, bad := range []string{"", "{}", `{"roas":[{"asn":1,"prefix":"x"}]}`, `{"roas":[{"asn":"ASx","prefix":"10.0.0.0/8"}]}`} {
		require.Error(t, v.Load(strings.NewReader(bad)))
	}
	n, _ := v.Status()
	assert.Equal(t, 4, n)
}

func TestRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "roas.json")
	require.NoError(t, os.WriteFile(path, []byte(export), 0o600))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for source, want := range map[string]int{path: 4, path + ".missing": 0, "http://127.0.0.1/roas.json": 0, "https://127.0.0.1:1/x": 0} {
		v := &rpki.Validator{}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		v.Refresh(ctx, source, time.Hour, log)
		cancel()
		n, _ := v.Status()
		assert.Equal(t, want, n, source)
	}
}
