package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// An identity is a key that somebody made for themselves. The other side knows
// it by its fingerprint, as with SSH, so nobody has to sign, renew or guard
// anything. The certificate around the key only serves TLS.

const (
	identityValidity = 100 * 365 * 24 * time.Hour
	keyBlock         = "PRIVATE KEY"
)

var fingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9_-]{43}$`)

// Identity is a key and its fingerprint.
type Identity struct {
	Fingerprint string
	cert        tls.Certificate
	key         []byte
}

// NewIdentity makes a key.
func NewIdentity() (*Identity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}
	return ParseIdentity(pem.EncodeToMemory(&pem.Block{Type: keyBlock, Bytes: der}))
}

// ParseIdentity reads what PEM returned.
func ParseIdentity(data []byte) (*Identity, error) {
	b, _ := pem.Decode(data)
	if b == nil || b.Type != keyBlock {
		return nil, errors.New("no private key found")
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("the key is not ECDSA")
	}
	tmpl, err := template("bgpexplorer", identityValidity)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("wrap key: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("wrap key: %w", err)
	}
	return &Identity{Fingerprint: Fingerprint(leaf), key: data, cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}, nil
}

// PEM is the private key.
func (i *Identity) PEM() []byte { return i.key }

// Fingerprint names the public key of a certificate. It fits into a URL and a
// shell command as it is.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "SHA256:" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// IsFingerprint tells whether a text can be a fingerprint.
func IsFingerprint(s string) bool { return fingerprint.MatchString(s) }

// Protocols that a collector with a key names in the TLS handshake.
const (
	// ProtoJoin asks whether a key is accepted.
	ProtoJoin = "bgpx-join/1"
	// ProtoKey announces a connection that uses keys and not an authority.
	ProtoKey = "bgpx-key/1"
	protoH2  = "h2"
)

// First is the side of a collector that meets the server for the first time. It
// takes any key, and has to remember it, as SSH does.
func (i *Identity) First(protocols ...string) *tls.Config {
	c := i.Client("", protocols...)
	c.VerifyConnection = nil
	return c
}

// Client is the side of a collector that knows the server by its key.
func (i *Identity) Client(server string, protocols ...string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: protocols, Certificates: []tls.Certificate{i.cert},
		// Not the name or an authority proves the server, but its key.
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection checks the key, on every connection
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || subtle.ConstantTimeCompare([]byte(Fingerprint(s.PeerCertificates[0])), []byte(server)) != 1 {
				return ErrWrongServer
			}
			return nil
		},
	}
}

// ErrWrongServer means that whoever answered does not have the server's key.
var ErrWrongServer = errors.New("the server has another key than the one that this collector knows. Either this is not your server, or its key was replaced. In that case, set BGPX_SERVER_KEY to the new one, or restart the collector if it was not approved yet")

// Server takes collectors with keys besides those with certificates from an
// authority. One of the two may be missing. Whether a key is accepted is for
// the caller to find out: here it is only proven that the peer has it.
func Server(identity func() *Identity, authority *tls.Config) *tls.Config {
	refuse := errors.New("this server takes no such collectors")
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			for _, p := range h.SupportedProtos {
				if p != ProtoJoin && p != ProtoKey {
					continue
				}
				id := identity()
				if id == nil {
					return nil, refuse
				}
				next := p
				if p == ProtoKey {
					next = protoH2
				}
				return &tls.Config{
					MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{id.cert}, NextProtos: []string{next},
					ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
				}, nil
			}
			if authority == nil {
				return nil, refuse
			}
			return authority, nil
		},
	}
}
