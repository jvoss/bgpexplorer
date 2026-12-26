// Package alert sends events that match rules to webhooks and Kafka.
//
// Each rule follows its source with a cursor that moves only after the
// destination accepted the events. Delivery is therefore in order and at least
// once: after a failure the same events, with the same IDs, are sent again.
package alert

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Destination kinds.
const (
	Webhook = "webhook"
	Kafka   = "kafka"
)

// Target says how to reach a destination.
type Target struct {
	URL    string `json:"url,omitempty"`
	Secret string `json:"secret,omitempty"`
	Token  string `json:"token,omitempty"` // Proves to the receiver who we are.
	Format string `json:"format,omitempty"`
	Topic  string `json:"topic,omitempty"`
}

// Error is a problem that whoever configures alerts can fix.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func bad(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

// Check validates a target and returns a summary that is safe to show.
func (t *Target) Check(kind string) (string, error) {
	if kind == Kafka {
		if !topicPattern.MatchString(t.Topic) || t.Topic == "." || t.Topic == ".." {
			return "", bad("A topic name has up to 249 letters, digits, dots, underscores and hyphens.")
		}
		return t.Topic, nil
	}
	if t.Format == "" {
		t.Format = FormatJSON
	}
	if _, ok := formats[t.Format]; !ok {
		return "", bad("%q is not a known format.", t.Format)
	}
	if t.Format == FormatPagerDuty {
		if t.Token == "" {
			return "", bad("PagerDuty needs the integration key of a service.")
		}
		if t.URL == "" {
			t.URL = pagerDutyURL
		}
	}
	if strings.ContainsAny(t.Token, "\r\n") {
		return "", bad("The token must be a single line.")
	}
	u, err := url.Parse(t.URL)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return "", bad("Enter a full URL that starts with https://.")
	}
	if u.User != nil {
		return "", bad("The URL must not contain a username or password.")
	}
	return u.Host, nil
}

// Box encrypts targets at rest.
type Box struct {
	aead   cipher.AEAD
	passes []byte
}

// ErrNoKey reports that encryption is not set up.
var ErrNoKey = errors.New("no secret key is configured")

// NewBox derives a key from a secret of at least 32 characters. Without a
// secret the box refuses to seal and open.
func NewBox(secret string) (*Box, error) {
	if secret == "" {
		return &Box{}, nil
	}
	if len(secret) < 32 {
		return nil, errors.New("the secret key must have at least 32 characters")
	}
	k := sha256.Sum256([]byte("bgpexplorer alert targets\x00" + secret))
	b, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	g, err := cipher.NewGCMWithRandomNonce(b)
	if err != nil {
		return nil, fmt.Errorf("create cipher: %w", err)
	}
	p := sha256.Sum256([]byte("bgpexplorer collector passes\x00" + secret))
	return &Box{aead: g, passes: p[:]}, nil
}

// CollectorPass lets one collector in without an administrator. Whoever knows the
// secret key can work it out, such as the chart for the collectors that it runs.
// Nobody can get from a pass to the key or to another pass. It is empty without
// a secret key.
func (b *Box) CollectorPass(name string) string {
	if b.passes == nil {
		return ""
	}
	h := hmac.New(sha256.New, b.passes)
	_, _ = h.Write([]byte(name))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Seal encrypts a target. The name is bound to it, so that swapping rows in
// the database does not redirect alerts.
func (b *Box) Seal(name string, t *Target) ([]byte, error) {
	if b.aead == nil {
		return nil, ErrNoKey
	}
	plain, err := json.Marshal(t) //nolint:gosec // the secret is about to be encrypted
	if err != nil {
		return nil, fmt.Errorf("encode target: %w", err)
	}
	return b.aead.Seal(nil, nil, plain, []byte(name)), nil //nolint:gosec // the cipher prepends a random nonce
}

// Open decrypts a target.
func (b *Box) Open(name string, sealed []byte) (*Target, error) {
	if b.aead == nil {
		return nil, ErrNoKey
	}
	plain, err := b.aead.Open(nil, nil, sealed, []byte(name))
	if err != nil {
		return nil, errors.New("cannot decrypt the destination; was the secret key changed?")
	}
	t := &Target{}
	if err := json.Unmarshal(plain, t); err != nil {
		return nil, fmt.Errorf("decode target: %w", err)
	}
	return t, nil
}

// SealText encrypts a short secret. What it belongs to is bound to it.
func (b *Box) SealText(purpose, text string) ([]byte, error) {
	if b.aead == nil {
		return nil, ErrNoKey
	}
	return b.aead.Seal(nil, nil, []byte(text), []byte("text\x00"+purpose)), nil //nolint:gosec // the cipher prepends a random nonce
}

// OpenText decrypts what SealText made.
func (b *Box) OpenText(purpose string, sealed []byte) (string, error) {
	if b.aead == nil {
		return "", ErrNoKey
	}
	plain, err := b.aead.Open(nil, nil, sealed, []byte("text\x00"+purpose))
	if err != nil {
		return "", errors.New("cannot decrypt a stored secret; was the secret key changed?")
	}
	return string(plain), nil
}

// NewSecret makes a webhook signing secret.
func NewSecret() string { return rand.Text() + rand.Text() }
