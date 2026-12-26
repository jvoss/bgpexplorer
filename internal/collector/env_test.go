package collector_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/collector"
)

func TestFromEnv(t *testing.T) {
	key := "SHA256:" + "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	from := func(more ...string) (*collector.Config, error) {
		env := map[string]string{"BGPX_SERVER": "bgp.example.net:7443", "BGPX_SERVER_KEY": key}
		for i := 0; i < len(more); i += 2 {
			env[more[i]] = more[i+1]
		}
		return collector.FromEnv(func(k string) string { return env[k] })
	}
	c, err := from()
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/bgpx", c.Spool.Dir)
	assert.Equal(t, "127.0.0.1:9101", c.Metrics.Listen)
	c, err = from("BGPX_METRICS_LISTEN", "off", "BGPX_SPOOL_MAX_GB", "2", "BGPX_COLLECTOR_NAME", "fra-1", "BGPX_SERVER_KEY", "")
	require.NoError(t, err)
	assert.Empty(t, c.Metrics.Listen)
	assert.Equal(t, int64(2<<30), c.Spool.MaxBytes)
	assert.Equal(t, "fra-1", c.ID)
	assert.Empty(t, c.Server.Fingerprint, "the address is enough")

	c, err = from("BGPX_SERVER", "")
	require.NoError(t, err)
	assert.Nil(t, c, "nothing is set, so a file is needed")
	for _, bad := range [][]string{{"BGPX_SERVER_KEY", "SHA256:short"}, {"BGPX_SPOOL_MAX_GB", "0"},
		{"BGPX_SPOOL_MAX_GB", "much"}, {"BGPX_COLLECTOR_NAME", "Not A Name"}, {"BGPX_SERVER", "no-port"}} {
		_, err := from(bad...)
		assert.Error(t, err, bad)
	}
}

func TestNameOfTheMachine(t *testing.T) {
	for host, want := range map[string]string{
		"fra-1": "fra-1", "FRA_1.Example.net": "fra-1.example.net", "-x-": "x", "": "", "3f2a9c01be77": "", "---": "",
	} {
		assert.Equal(t, want, collector.NameOf(host), host)
	}
}
