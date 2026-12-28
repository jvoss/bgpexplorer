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
	for _, bad := range []string{"", "{}", `{"roas":[{"asn":1,"prefix":"x"}]}`, `{"roas":[{"asn":"ASx","prefix":"10.0.0.0/8"}]}`,
		"[]", `{"roas":null}`, `{"roas":{}}`, `{"roas":[1]}`, `{"other":[`, `{"roas"`, export[:len(export)-1], export[:len(export)-2], export[:len(export)-30]} {
		require.Error(t, v.Load(strings.NewReader(bad)), bad)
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

func TestPath(t *testing.T) {
	var v rpki.Validator
	st, _ := v.Path([]uint32{1, 2})
	assert.Equal(t, rpki.Unknown, st)
	// 10 and 20 buy from 1 and 2. 1 and 2 have no providers. 30 buys from both.
	require.NoError(t, v.Load(strings.NewReader(`{"roas":[{"asn":1,"prefix":"10.0.0.0/8","maxLength":8}], "aspas":[
		{"customer_asid":10,"providers":[1]},{"customer_asid":20,"providers":[2]},{"customer_asid":30,"providers":[1,2]},
		{"customer":"AS1","providers":["AS0"]},{"customer":"AS2","providers":["AS0"]}]}`)))
	assert.Equal(t, 5, v.ASPAs())
	for _, c := range []struct {
		path     []uint32
		want     rpki.State
		suspects []uint32
	}{
		{nil, rpki.Valid, nil},
		{[]uint32{10}, rpki.Valid, nil},
		{[]uint32{1, 10}, rpki.Valid, nil},
		{[]uint32{20, 2, 1, 10}, rpki.Valid, nil},                         // Up, across, down.
		{[]uint32{20, 20, 2, 1, 1, 10}, rpki.Valid, nil},                  // Prepending says nothing.
		{[]uint32{2, 30, 1, 10}, rpki.Invalid, []uint32{30}},              // A customer between two providers.
		{[]uint32{2, 99, 98, 97, 10}, rpki.Invalid, []uint32{97, 98, 99}}, // 10 says that 97 is no provider of it, and nobody else says anything.
		{[]uint32{98, 97, 99}, rpki.NotFound, nil},
	} {
		st, suspects := v.Path(c.path)
		assert.Equal(t, c.want, st, "%v", c.path)
		assert.Equal(t, c.suspects, suspects, "%v", c.path)
	}
	require.Error(t, v.Load(strings.NewReader(`{"roas":[{"asn":1,"prefix":"10.0.0.0/8"}],"aspas":[{"customer":"x"}]}`)))
	require.Error(t, v.Load(strings.NewReader(`{"roas":[{"asn":1,"prefix":"10.0.0.0/8"}],"aspas":[{"customer":1,"providers":["x"]}]}`)))
}
