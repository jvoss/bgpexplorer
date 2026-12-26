package communities_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/communities"
)

const list = `# AS174, from its guide
174:22001,Austria
174:3xxx,Peer in region $0
174:300x,Peer number $0 of the first region
65000:0:nnn,Do not announce to AS$0
65000:x:nnn,Prepend $0 times to AS$1
65000:100-200,Customer pop
<ASN>:1914:2,Continent: Africa
nonsense
65000:abc,not a community
rt 65000:1,skipped
`

func TestFind(t *testing.T) {
	es, err := communities.Parse(strings.NewReader(list))
	require.NoError(t, err)
	x := communities.NewIndex([]communities.Entry{{"174:22001", "Vienna"}}, es)
	for c, want := range map[string]string{
		"174:22001": "Vienna", "174:3002": "Peer number 2 of the first region", "174:3502": "Peer in region 5", "174:9": "",
		"65000:0:6939": "Do not announce to AS6939", "65000:3:6939": "Prepend 3 times to AS6939",
		"65000:150": "Customer pop", "65000:201": "", "6939:1914:2": "Continent: Africa", "": "", "no-export": "Must not leave this AS or confederation",
	} {
		assert.Equal(t, want, x.Find(c), c)
	}
}

func TestArchive(t *testing.T) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, text := range map[string]string{"x/communities/as174.txt": list, "x/README.md": "1:1,not this one"} {
		require.NoError(t, w.WriteHeader(&tar.Header{Name: name, Size: int64(len(text)), Mode: 0o600, Typeflag: tar.TypeReg}))
		_, err := w.Write([]byte(text))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	require.NoError(t, z.Close())
	whole := b.Bytes()
	es, err := communities.Parse(bytes.NewReader(whole))
	require.NoError(t, err)
	assert.Len(t, es, 7)
	_, err = communities.Parse(bytes.NewReader(whole[:len(whole)/2]))
	require.Error(t, err)
	_, err = communities.Parse(strings.NewReader("\x1f\x8bnot an archive"))
	require.Error(t, err)
	_, err = communities.Parse(strings.NewReader("<html>"))
	require.Error(t, err)
	_, err = communities.Parse(strings.NewReader(strings.Repeat("1:1,a\n", 200_001)))
	require.Error(t, err)
	_, err = communities.Parse(strings.NewReader(strings.Repeat("a", 1<<20)))
	require.Error(t, err)
}

func TestCheck(t *testing.T) {
	for _, ok := range []string{"65000:1", "65000:1:2", "65000:x0", "65000:nnn", "65000:1-5", "nnn:666", "65000:nnn:0"} {
		require.NoError(t, communities.Check(ok), ok)
	}
	for _, bad := range []string{"", "65000", "65000:", "65000:.*", "a:b", "1:2:3:4", strings.Repeat("1", 70) + ":1"} {
		require.Error(t, communities.Check(bad), bad)
	}
}
