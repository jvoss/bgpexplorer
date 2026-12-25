// Package join is how a collector that nobody knows yet asks to be accepted.
//
// It is one short question and one short answer inside TLS, before anything
// else of the server can be reached. Both sides have proven their keys by then.
package join

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jvoss/bgpexplorer/internal/pki"
)

const (
	maxSize = 4 << 10
	// Timeout is how long a question and its answer may take.
	Timeout = 15 * time.Second
	// Denied is what the server says when it ends a connection because the
	// collector may no longer have one.
	Denied = "this collector is no longer accepted"
)

// ErrDenied is Denied on the side of the collector.
var ErrDenied = errors.New(Denied)

// IDPattern is what collectors can be called.
var IDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// State is where a collector stands.
type State string

// The states. Busy says nothing about the collector.
const (
	Accepted State = "accepted"
	Waiting  State = "waiting" // For an administrator.
	Refused  State = "refused"
	Revoked  State = "revoked"
	Closed   State = "closed" // The server takes no requests.
	Busy     State = "busy"
)

// Request is what a collector says about itself. None of it is proven.
type Request struct {
	Name     string `json:"name"`
	Location string `json:"location"`
	Version  string `json:"version"`
	Code     string `json:"code,omitempty"`
}

// Answer is what the server says.
type Answer struct {
	State   State  `json:"state"`
	ID      string `json:"id,omitempty"` // Its name, once accepted.
	Message string `json:"message,omitempty"`
}

// Clean removes what does not belong in a line of text.
func Clean(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "")))
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit])
	}
	return s
}

// Read takes a question from a connection.
func Read(c io.Reader) (*Request, error) {
	r := &Request{}
	if err := json.NewDecoder(io.LimitReader(c, maxSize)).Decode(r); err != nil {
		return nil, fmt.Errorf("read request: %w", err)
	}
	if !IDPattern.MatchString(r.Name) {
		r.Name = ""
	}
	r.Location, r.Version, r.Code = Clean(r.Location, 100), Clean(r.Version, 50), Clean(r.Code, 100)
	return r, nil
}

// Write answers it.
func Write(c io.Writer, a *Answer) error {
	if err := json.NewEncoder(c).Encode(a); err != nil {
		return fmt.Errorf("answer request: %w", err)
	}
	return nil
}

// Ask asks a server whether it accepts a key. An error means that there was no
// answer, not that there was a bad one.
func Ask(ctx context.Context, address string, id *pki.Identity, server string, r *Request) (*Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: id.Client(server, pki.ProtoJoin)}
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("reach the server: %w", err)
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if err := json.NewEncoder(c).Encode(r); err != nil {
		return nil, fmt.Errorf("ask the server: %w", err)
	}
	a := &Answer{}
	if err := json.NewDecoder(io.LimitReader(c, maxSize)).Decode(a); err != nil {
		return nil, fmt.Errorf("read the server's answer: %w", err)
	}
	if a.State == Accepted && !IDPattern.MatchString(a.ID) {
		return nil, errors.New("the server's answer has no name")
	}
	a.Message = Clean(a.Message, 500)
	return a, nil
}
