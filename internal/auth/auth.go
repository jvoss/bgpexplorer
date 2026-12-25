// Package auth turns credentials into principals.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/jvoss/bgpexplorer/internal/metastore"
)

// Role is a level of access. Each role includes the ones before it.
type Role string

// Roles.
const (
	Guest    Role = "guest"    // Did not sign in. Sees what an access rule opens.
	Limited  Role = "limited"  // Signed in, but sees only what an access rule opens.
	Viewer   Role = "viewer"   // Reads routes, history, analytics and anomalies.
	Operator Role = "operator" // Also edits the VRF catalog and handles anomalies.
	Admin    Role = "admin"    // Also manages users, keys and collectors.
)

var order = []Role{Viewer, Operator, Admin}

// Capped returns p with no more than the role that its key allows.
func (p Principal) Capped() Principal {
	if p.Most != "" && !p.Most.Allows(p.Role) && p.Role.Allows(p.Most) {
		p.Role = p.Most
	}
	return p
}

// Allows reports whether r includes the access of need. Guests, limited
// accounts and unknown roles get nothing.
func (r Role) Allows(need Role) bool {
	have, want := slices.Index(order, r), slices.Index(order, need)
	return have >= 0 && want >= 0 && have >= want
}

// Session lifetimes.
const (
	SessionLifetime = 12 * time.Hour
	SessionIdle     = 2 * time.Hour
	keyPrefix       = "bgpx_"
)

// Errors callers can act on. ErrDenied never says which part was wrong.
var (
	ErrDenied       = errors.New("wrong username or password")
	ErrWeakPassword = errors.New("password must have 12 to 256 characters and must not contain the username")
)

// Principal is an authenticated caller.
type Principal struct {
	Name   string // Unique across users and keys.
	Role   Role
	UserID int64    // Zero unless there is an account.
	Groups []string // At the identity provider.
	SSO    bool     // Groups and access rules decide the role.
	Most   Role     // Limits what a personal key can do. Empty does not.
	Via    string   // How they were recognized: session, sso, proxy, key or guest.
}

// Service authenticates against the metadata store.
type Service struct {
	meta *metastore.Store
	// slots bounds memory: each hash takes 19 MiB.
	slots chan struct{}
	decoy string

	// KeysPauseAfter stops personal keys of people of an identity provider who
	// have not signed in for so long. Zero never does.
	KeysPauseAfter time.Duration
}

// New returns a service.
func New(meta *metastore.Store) *Service {
	return &Service{meta: meta, slots: make(chan struct{}, 4), decoy: hash("decoy")}
}

// Parameters recommended by the OWASP password storage guidance.
const (
	argonTime, argonMemory, argonThreads = 2, 19 * 1024, 1
	argonKey                             = 32
)

func hash(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // Never fails; the runtime aborts instead.
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKey)
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, enc(salt), enc(key))
}

func verify(password, encoded string) bool {
	var v, m, t uint32
	var p uint8
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	if _, err := fmt.Sscanf(parts[2], "v=%d", &v); err != nil || v != argon2.Version {
		return false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || p == 0 || t == 0 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) != argonKey {
		return false
	}
	return subtle.ConstantTimeCompare(argon2.IDKey([]byte(password), salt, t, m, p, argonKey), want) == 1
}

func (s *Service) slot(ctx context.Context) (func(), error) {
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for password check: %w", ctx.Err())
	}
}

// HashPassword checks a new password against policy and hashes it.
func (s *Service) HashPassword(ctx context.Context, username, password string) (string, error) {
	n := utf8.RuneCountInString(password)
	if n < 12 || n > 256 || strings.Contains(strings.ToLower(password), strings.ToLower(username)) {
		return "", ErrWeakPassword
	}
	release, err := s.slot(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	return hash(password), nil
}

// CheckPassword finds the account that matches the credentials. It takes the
// same time whether or not the account exists.
func (s *Service) CheckPassword(ctx context.Context, username, password string) (metastore.User, error) {
	u, err := s.meta.UserByName(ctx, username)
	if err != nil && !errors.Is(err, metastore.ErrNotFound) {
		return metastore.User{}, err
	}
	encoded := u.PasswordHash
	if err != nil || u.SSO {
		encoded = s.decoy
	}
	release, serr := s.slot(ctx)
	if serr != nil {
		return metastore.User{}, serr
	}
	defer release()
	if ok := verify(password, encoded); !ok || err != nil || u.Disabled || u.SSO {
		return metastore.User{}, ErrDenied
	}
	return u, nil
}

func digest(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Login checks credentials and opens a session.
func (s *Service) Login(ctx context.Context, username, password string) (metastore.User, string, error) {
	u, err := s.CheckPassword(ctx, username, password)
	if err != nil {
		return u, "", err
	}
	token := newToken()
	return u, token, s.meta.CreateSession(ctx, u.ID, digest(token), time.Now().Add(SessionLifetime))
}

// LoginSSO opens a session for somebody the identity provider vouches for.
func (s *Service) LoginSSO(ctx context.Context, subject, name, role string, groups []string) (metastore.User, string, error) {
	u, err := s.meta.SaveSSOUser(ctx, subject, name, role, groups)
	if err != nil {
		return u, "", err
	}
	if u.Disabled {
		return u, "", ErrDenied
	}
	token := newToken()
	return u, token, s.meta.CreateSession(ctx, u.ID, digest(token), time.Now().Add(SessionLifetime))
}

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.meta.DeleteSession(ctx, digest(token))
}

// Session resolves a session token.
func (s *Service) Session(ctx context.Context, token string) (Principal, error) {
	u, err := s.meta.SessionUser(ctx, digest(token), SessionIdle)
	if err != nil {
		return Principal{}, err
	}
	via := "session"
	if u.SSO {
		via = "sso"
	}
	return Principal{Name: u.Username, Role: Role(u.Role), UserID: u.ID, Groups: u.Groups, SSO: u.SSO, Via: via}, nil
}

// Key resolves an API key. A personal one gives the access of its owner, up to
// the role of the key.
func (s *Service) Key(ctx context.Context, key string) (Principal, error) {
	if !strings.HasPrefix(key, keyPrefix) {
		return Principal{}, metastore.ErrNotFound
	}
	k, err := s.meta.UseAPIKey(ctx, digest(key))
	if err != nil {
		return Principal{}, err
	}
	if k.UserID == nil {
		return Principal{Name: fmt.Sprintf("key:%d:%s", k.ID, k.Name), Role: Role(k.Role), Via: "key"}, nil
	}
	u, err := s.meta.User(ctx, *k.UserID)
	if err != nil {
		return Principal{}, err
	}
	if u.Disabled || u.SSO && s.gone(&u) {
		return Principal{}, metastore.ErrNotFound
	}
	p := Principal{Name: u.Username, Role: Role(u.Role), UserID: u.ID, Groups: u.Groups, SSO: u.SSO, Via: "key", Most: Role(k.Role)}
	return p.Capped(), nil
}

// gone reports that somebody has not signed in for so long that they may have
// left. The identity provider tells this system only at a sign-in.
func (s *Service) gone(u *metastore.User) bool {
	return s.KeysPauseAfter > 0 && (u.LastLoginAt == nil || time.Since(*u.LastLoginAt) > s.KeysPauseAfter)
}

// CreateKey issues an API key. The secret is returned once and not stored.
func (s *Service) CreateKey(ctx context.Context, k *metastore.APIKey) (metastore.APIKey, string, error) {
	secret := keyPrefix + newToken()
	n := *k
	n.Hint = secret[:len(keyPrefix)+4]
	saved, err := s.meta.CreateAPIKey(ctx, &n, digest(secret))
	return saved, secret, err
}
