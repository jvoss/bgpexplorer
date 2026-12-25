package asnames_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/asnames"
)

func TestParse(t *testing.T) {
	names, err := asnames.Parse(strings.NewReader("asn,name\n13335 CLOUDFLARENET - Cloudflare, Inc., US\nAS174\tCOGENT-174, US\n\"3356\",\"Lumen\"\n" +
		"0 -Reserved AS-, ZZ\n64512 -Reserved AS-, ZZ\n99999999999 Too big\n1299|Arelion\x1b[31m\n<html>\n"))
	require.NoError(t, err)
	assert.Equal(t, map[uint32]string{13335: "CLOUDFLARENET - Cloudflare, Inc., US", 174: "COGENT-174, US", 3356: "Lumen", 1299: "Arelion[31m"}, names)
	_, err = asnames.Parse(strings.NewReader("<html>not a list</html>"))
	require.ErrorIs(t, err, asnames.ErrEmpty)
	_, err = asnames.Parse(strings.NewReader(strings.Repeat("x", 2<<20)))
	require.Error(t, err)
	assert.Len(t, asnames.Clean(strings.Repeat("ab ", 200)), 200)
}

func TestReserved(t *testing.T) {
	for asn, want := range map[uint32]string{64512: "Private use", 4200000001: "Private use", 64500: "Documentation", 65536: "Documentation", 23456: "AS_TRANS", 0: "Reserved", 65535: "Reserved", 13335: ""} {
		assert.Equal(t, want, asnames.Reserved(asn), asn)
	}
}
