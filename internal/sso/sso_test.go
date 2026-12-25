package sso_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jvoss/bgpexplorer/internal/sso"
)

// provider is a small OpenID Connect provider.
type provider struct {
	*httptest.Server
	key       *rsa.PrivateKey
	challenge string
	claims    map[string]any
	info      map[string]any
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p := &provider{key: key}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v) //nolint:errchkjson // plain maps
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/keys",
			"userinfo_endpoint": p.URL + "/info", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "good" || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: p.key, KeyID: "k"}}, nil)
		if err != nil {
			panic(err)
		}
		raw, err := jwt.Signed(s).Claims(p.claims).Serialize()
		if err != nil {
			panic(err)
		}
		reply(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": raw})
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) { reply(w, p.info) })
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func TestSignIn(t *testing.T) {
	idp := newProvider(t)
	cfg := sso.Config{Issuer: idp.URL, ClientID: "bgpx", ClientSecret: "s", PublicURL: "https://bgp.example.net/", Label: "Example", Scopes: []string{"groups"},
		NameClaim: "preferred_username", GroupsClaim: "realm.roles"}
	require.NoError(t, cfg.Check())
	p := sso.New(&cfg)
	assert.Equal(t, "Example", p.Label())

	type result struct {
		id  sso.Identity
		err error
	}
	// try runs a sign-in in which change may tamper with the token.
	try := func(code string, change func(claims map[string]any), state func(string) string) result {
		to, keep, err := p.Start()
		require.NoError(t, err)
		u, err := url.Parse(to)
		require.NoError(t, err)
		q := u.Query()
		assert.Equal(t, "https://bgp.example.net"+sso.CallbackPath, q.Get("redirect_uri"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
		idp.challenge = q.Get("code_challenge")
		idp.claims = map[string]any{"iss": idp.URL, "aud": "bgpx", "sub": "42", "nonce": q.Get("nonce"), "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"preferred_username": "Ada", "realm": map[string]any{"roles": []string{"noc", "x"}}}
		if change != nil {
			change(idp.claims)
		}
		st := q.Get("state")
		if state != nil {
			st = state(st)
		}
		id, err := p.Finish(t.Context(), keep, st, code)
		return result{id, err}
	}
	got := try("good", nil, nil)
	require.NoError(t, got.err)
	assert.Equal(t, sso.Identity{Subject: idp.URL + "\n42", Name: "ada", Groups: []string{"noc", "x"}}, got.id)

	require.ErrorIs(t, try("good", nil, func(string) string { return "other" }).err, sso.ErrBadReply)
	require.ErrorIs(t, try("good", nil, func(string) string { return "" }).err, sso.ErrBadReply)
	require.ErrorIs(t, try("good", func(c map[string]any) { c["nonce"] = "replayed" }, nil).err, sso.ErrBadReply)
	require.Error(t, try("bad", nil, nil).err)
	for name, v := range map[string]any{"aud": "another", "iss": "https://evil.example", "exp": time.Now().Add(-time.Hour).Unix()} {
		require.Error(t, try("good", func(c map[string]any) { c[name] = v }, nil).err, name)
	}
	require.ErrorIs(t, try("good", func(c map[string]any) { c["preferred_username"] = "a b<script>" }, nil).err, sso.ErrNoName)

	// Groups and names may only be in the user details.
	bare := func(c map[string]any) { delete(c, "realm"); delete(c, "preferred_username") }
	idp.info = map[string]any{"sub": "42", "email": "ada@example.net", "realm": map[string]any{"roles": "net"}}
	got = try("good", bare, nil)
	require.NoError(t, got.err)
	assert.Equal(t, "ada@example.net", got.id.Name)
	assert.Equal(t, []string{"net"}, got.id.Groups)
	idp.info["email_verified"] = false
	require.ErrorIs(t, try("good", bare, nil).err, sso.ErrNoName, "anyone can claim an address that nobody checked")
	idp.info["sub"] = "43"
	require.ErrorIs(t, try("good", bare, nil).err, sso.ErrBadReply)

	idp.Close()
	_, _, err := sso.New(&cfg).Start()
	require.Error(t, err)
}

func TestRolesAndChecks(t *testing.T) {
	r := sso.Roles{Viewers: []string{"a"}}
	assert.Empty(t, r.For([]string{"b"}))
	assert.Equal(t, "viewer", r.For([]string{"b", "a"}))
	good := sso.Config{Issuer: "https://x", PublicURL: "https://y", ClientID: "c"}
	require.NoError(t, good.Check())
	for _, change := range []func(*sso.Config){func(c *sso.Config) { c.Issuer = "x" }, func(c *sso.Config) { c.PublicURL = "" }, func(c *sso.Config) { c.ClientID = "" }} {
		c := good
		change(&c)
		require.Error(t, c.Check())
	}
}

func TestProxy(t *testing.T) {
	p := &sso.Proxy{UserHeader: "U", GroupsHeader: "G", From: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}}
	require.NoError(t, p.Check())
	require.Error(t, (&sso.Proxy{}).Check())
	h := http.Header{"U": {"Ada"}, "G": {"x, noc"}}
	id, ok, err := p.Identify(netip.MustParseAddr("::ffff:10.0.0.1"), h.Get)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []string{"x", "noc"}, id.Groups)
	_, ok, _ = p.Identify(netip.MustParseAddr("10.0.0.2"), h.Get)
	assert.False(t, ok, "only the proxy may name people")
	h.Set("U", "a b")
	_, _, err = p.Identify(netip.MustParseAddr("10.0.0.1"), h.Get)
	require.ErrorIs(t, err, sso.ErrNoName)
	h.Del("U")
	_, ok, err = p.Identify(netip.MustParseAddr("10.0.0.1"), h.Get)
	require.NoError(t, err)
	assert.False(t, ok)
	var none *sso.Proxy
	_, ok, _ = none.Identify(netip.MustParseAddr("10.0.0.1"), h.Get)
	assert.False(t, ok)
}
