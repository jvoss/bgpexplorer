package bgpdecode_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
)

func TestNotificationInWords(t *testing.T) {
	said := func(text string) []byte { return append([]byte{byte(len(text))}, text...) }
	for _, x := range []struct {
		name      string
		code, sub uint8
		data      []byte
		want      string
	}{
		{"limit without details", 6, 1, nil, "maximum number of prefixes reached (code 6/1)"},
		{"limit", 6, 1, []byte{0, 1, 1, 0, 0, 3, 232}, "maximum number of prefixes reached, 1000 for ipv4-unicast (code 6/1)"},
		{"limit of a family that we do not know", 6, 1, []byte{9, 9, 9, 0, 0, 3, 232}, "maximum number of prefixes reached (code 6/1)"},
		{"shutdown", 6, 2, nil, "administrative shutdown (code 6/2)"},
		{"shutdown with a message", 6, 2, said("Maintenance until 04:00"), `administrative shutdown, "Maintenance until 04:00" (code 6/2)`},
		{"reset with a message that hides things", 6, 4, said("a\x00\nb\"\u202e\xff"), `administrative reset, "a b" (code 6/4)`},
		{"message that claims to be longer", 6, 2, []byte{200, 'h', 'i'}, "administrative shutdown (code 6/2)"},
		{"very long message", 6, 2, said(strings.Repeat("é", 120)), `administrative shutdown, "` + strings.Repeat("é", 75) + `" (code 6/2)`},
		{"hard reset", 6, 9, append([]byte{6, 2}, said("bye")...), `hard reset, administrative shutdown, "bye" (code 6/9)`},
		{"hard reset in a hard reset", 6, 9, []byte{6, 9, 6, 9}, "hard reset (code 6/9)"},
		{"hold timer", 4, 0, nil, "hold timer expired (code 4/0)"},
		{"bad AS", 2, 2, []byte{0, 1}, "neighbor has another AS number than configured (code 2/2)"},
		{"unknown detail", 6, 200, nil, "session ended (code 6/200)"},
		{"unknown", 77, 3, nil, "unknown error (code 77/3)"},
	} {
		assert.Equal(t, x.want, bgpdecode.Notification(x.code, x.sub, x.data), x.name)
	}
}
