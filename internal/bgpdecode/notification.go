package bgpdecode

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
)

// maxMessage is how much is kept of what the operator of a neighbor wrote.
const maxMessage = 150

const (
	cease         = 6
	maxPrefixes   = 1
	adminShutdown = 2
	adminReset    = 4
	hardReset     = 9
)

var errorNames = map[uint8]string{
	1: "message with a broken header", 2: "OPEN refused", 3: "UPDATE with an error", 4: "hold timer expired",
	5: "unexpected message", cease: "session ended", 7: "ROUTE-REFRESH with an error",
}

// Those that say more than the error itself.
var detailNames = map[[2]uint8]string{
	{2, 1}: "unsupported BGP version", {2, 2}: "neighbor has another AS number than configured", {2, 3}: "unacceptable router ID",
	{2, 4}: "unsupported option in OPEN", {2, 6}: "unacceptable hold time", {2, 7}: "a required capability is missing", {2, 11}: "BGP roles do not match",
	{3, 1}: "UPDATE with malformed attributes", {3, 2}: "UPDATE with an unknown required attribute", {3, 3}: "UPDATE without a required attribute",
	{3, 8}: "UPDATE with an invalid next hop", {3, 10}: "UPDATE with an invalid prefix", {3, 11}: "UPDATE with a malformed AS path",
	{cease, maxPrefixes}: "maximum number of prefixes reached", {cease, adminShutdown}: "administrative shutdown",
	{cease, 3}: "neighbor removed from the configuration", {cease, adminReset}: "administrative reset", {cease, 5}: "connection rejected",
	{cease, 6}: "configuration changed", {cease, 7}: "two connections at once, one was closed", {cease, 8}: "out of resources",
	{cease, hardReset}: "hard reset", {cease, 10}: "BFD found the path down",
}

// Notification says in words why a BGP session ended (RFC 4271, 4486, 8538
// and 9003).
func Notification(code, sub uint8, data []byte) string {
	return fmt.Sprintf("%s (code %d/%d)", inWords(code, sub, data), code, sub)
}

func inWords(code, sub uint8, data []byte) string {
	text := detailNames[[2]uint8{code, sub}]
	if text == "" {
		text = errorNames[code]
	}
	if text == "" {
		return "unknown error"
	}
	if code != cease {
		return text
	}
	switch sub {
	case maxPrefixes:
		if len(data) >= 7 {
			family := bgp.NewFamily(binary.BigEndian.Uint16(data), data[2])
			if name, ok := FamilyName(family); ok {
				text += fmt.Sprintf(", %d for %s", binary.BigEndian.Uint32(data[3:]), name)
			}
		}
	case adminShutdown, adminReset:
		if len(data) > 0 && len(data) > int(data[0]) {
			said := strings.ReplaceAll(string(data[1:1+int(data[0])]), `"`, "")
			if said = Printable(said, maxMessage); said != "" {
				text += `, "` + said + `"`
			}
		}
	case hardReset: // It has the real reason inside.
		if len(data) >= 2 && (data[0] != cease || data[1] != hardReset) {
			text += ", " + inWords(data[0], data[1], data[2:])
		}
	}
	return text
}

// Printable makes text from a router fit to be shown: one line without anything
// invisible, in at most so many bytes.
func Printable(s string, most int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.Join(strings.Fields(s), " ")))
	for len(s) > most {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}
