// Package join is how a collector that nobody knows yet asks to be accepted.
//
// It is one short question and one short answer inside TLS, before anything
// else of the server can be reached. Both sides have proven their keys by then.
package join

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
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
	// ProtoProof keeps proofs from being good for anything else.
	ProtoProof   = "bgpx-proof/1"
	protoWelcome = "bgpx-welcome/1"
	// Timeout is how long a question and its answer may take.
	Timeout = 15 * time.Second
	// Denied is what the server says when it ends a connection because the
	// collector may no longer have one.
	Denied = "this collector is no longer accepted"
)

// ErrUnproven means that a server said yes, but does not know the pass. It is not
// the one that the pass is from.
var ErrUnproven = errors.New("a server accepted this collector without knowing its pass. Either this is not your server, or the pass is from another one. If you trust it, set server.fingerprint to its key")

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
	// Proof shows that it has the pass for its name, without telling the pass.
	Proof string `json:"proof,omitempty"`
}

// Answer is what the server says.
type Answer struct {
	State   State  `json:"state"`
	ID      string `json:"id,omitempty"` // Its name, once accepted.
	Message string `json:"message,omitempty"`
	// Proof shows that the server knows the pass too, so that a collector which
	// has one trusts no other server.
	Proof string `json:"proof,omitempty"`
	// Server is the fingerprint of the key that the server proved to have.
	Server string `json:"-"`
}

// Prove makes a proof from a pass. It holds for one collector and one server, so
// that whoever sits in between cannot use it.
func Prove(pass, name, collector, server string) string {
	return prove(ProtoProof, pass, name, collector, server)
}

// Welcome is the proof of the server in return.
func Welcome(pass, name, collector, server string) string {
	return prove(protoWelcome, pass, name, collector, server)
}

func prove(what, pass, name, collector, server string) string {
	if pass == "" {
		return ""
	}
	h := hmac.New(sha256.New, []byte(pass))
	_, _ = h.Write([]byte(what + "\x00" + name + "\x00" + collector + "\x00" + server))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Proven checks a proof.
func Proven(proof, pass, name, collector, server string) bool {
	return pass != "" && hmac.Equal([]byte(proof), []byte(Prove(pass, name, collector, server)))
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
	r.Location, r.Version, r.Proof = Clean(r.Location, 100), Clean(r.Version, 50), Clean(r.Proof, 100)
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
// answer, not that there was a bad one. Without a key of the server, it takes
// whichever the server has, and the answer tells it. The pass may be empty. With
// one, an unknown server has to prove that it knows it before its yes counts.
func Ask(ctx context.Context, address string, id *pki.Identity, server, pass string, r *Request) (*Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	conf := id.Client(server, pki.ProtoJoin)
	if server == "" {
		conf = id.First(pki.ProtoJoin)
	}
	d := tls.Dialer{NetDialer: &net.Dialer{}, Config: conf}
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("reach the server: %w", err)
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	tc, ok := c.(*tls.Conn)
	if !ok || len(tc.ConnectionState().PeerCertificates) == 0 {
		return nil, errors.New("the server showed no key")
	}
	seen := pki.Fingerprint(tc.ConnectionState().PeerCertificates[0])
	q := *r
	q.Proof = Prove(pass, r.Name, id.Fingerprint, seen)
	if err := json.NewEncoder(c).Encode(&q); err != nil {
		return nil, fmt.Errorf("ask the server: %w", err)
	}
	a := &Answer{}
	if err := json.NewDecoder(io.LimitReader(c, maxSize)).Decode(a); err != nil {
		return nil, fmt.Errorf("read the server's answer: %w", err)
	}
	if a.State == Accepted && !IDPattern.MatchString(a.ID) {
		return nil, errors.New("the server's answer has no name")
	}
	if a.State == Accepted && server == "" && pass != "" && !hmac.Equal([]byte(a.Proof), []byte(Welcome(pass, r.Name, id.Fingerprint, seen))) {
		return nil, ErrUnproven
	}
	a.Message, a.Server = Clean(a.Message, 500), seen
	return a, nil
}
