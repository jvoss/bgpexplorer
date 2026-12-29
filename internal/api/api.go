// Package api serves the HTTP API and the web interface.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/bogons"
	"github.com/jvoss/bgpexplorer/internal/live"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/monitor"
	"github.com/jvoss/bgpexplorer/internal/netbox"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rpki"
	"github.com/jvoss/bgpexplorer/internal/search"
	"github.com/jvoss/bgpexplorer/internal/sources"
	"github.com/jvoss/bgpexplorer/internal/sso"
	"github.com/jvoss/bgpexplorer/internal/version"
)

// Config sets up the server.
type Config struct {
	// TrustedProxies may set X-Forwarded-For.
	TrustedProxies []netip.Prefix
	// PlainHTTP serves cookies without the Secure attribute, for development
	// without TLS.
	PlainHTTP bool
	// SSO may be nil.
	SSO   *sso.Provider
	Roles sso.Roles // Groups with a role, besides the access rules.
	// Passwords says whether accounts of this site may sign in. Nil leaves that
	// to administrators.
	Passwords *bool
	// LastingKeys allows API keys that never expire.
	LastingKeys bool
	// PersonalKeys lets people make keys for themselves. Those of people from an
	// identity provider pause KeysPauseAfter their last sign-in.
	PersonalKeys   bool
	KeysPauseAfter time.Duration
	// NoMCP turns off the tools for agents.
	NoMCP bool
	// Settings are what the server was started with, without secrets.
	Settings []Setting
	// CollectorImage is what people are told to run.
	CollectorImage string
	// ServerAddress is where they tell it to find the server, and whether that
	// was worked out and not set.
	ServerAddress        string
	ServerAddressGuessed bool
	// Proxy may be nil.
	Proxy *sso.Proxy
	// HoldRoutes is for how long routes stay after their session has ended.
	HoldRoutes time.Duration
}

const (
	maxBody        = 2 << 20
	maxListBody    = 24 << 20 // The public list of AS names has 5 MB.
	requestTimeout = 60 * time.Second
	readsPerSecond = 20
	readBurst      = 100
	maxConcurrent  = 8 // Per principal, so that one client cannot use every database slot.
)

// Server holds what handlers need.
type Server struct {
	out    *sources.Set
	netbox *netbox.Client
	routes *routestore.Store
	meta   *metastore.Store
	auth   *auth.Service
	rpki   *rpki.Validator
	bogons *bogons.Set
	box    *alert.Box
	sender *alert.Sender
	log    *slog.Logger
	cfg    Config

	requests    *auth.Limiter
	logins      *auth.Limiter // Failed logins, by address and by account.
	inFlight    *concurrency
	hub         *live.Hub
	closing     <-chan struct{}
	health      *Health
	cache       cache
	communities atomic.Pointer[communityIndex]

	duration *prometheus.HistogramVec
}

// Deps are the parts the API works with.
type Deps struct {
	Routes *routestore.Store
	Meta   *metastore.Store
	RPKI   *rpki.Validator
	Bogons *bogons.Set
	Box    *alert.Box
	Sender *alert.Sender
	Hub    *live.Hub
	// Closing ends open streams, which would otherwise hold up a shutdown.
	Closing <-chan struct{}
	Outside *sources.Set
	NetBox  *netbox.Client
	// Health may be nil, which means that everything works.
	Health *Health
}

// New returns the API and web interface as one handler.
func New(d Deps, cfg Config, reg prometheus.Registerer, log *slog.Logger) http.Handler {
	s := &Server{
		routes: d.Routes, meta: d.Meta, auth: auth.New(d.Meta), rpki: d.RPKI, bogons: d.Bogons, box: d.Box, sender: d.Sender, log: log, cfg: cfg, hub: d.Hub, closing: d.Closing, health: d.Health, out: d.Outside, netbox: d.NetBox,
		requests: auth.NewLimiter(readsPerSecond, readBurst),
		logins:   auth.NewLimiter(1.0/30, 8),
		inFlight: &concurrency{n: map[string]int{}},
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "bgpx_api_request_duration_seconds", Help: "API latency.",
			Buckets: []float64{.005, .025, .1, .25, .5, 1, 2.5, 5, 10, 30}}, []string{"operation", "status"}),
	}
	s.auth.KeysPauseAfter = cfg.KeysPauseAfter
	d.Routes.Explain(s.explain)
	d.Hub.First(s.changed)
	reg.MustRegister(s.duration)
	mux := http.NewServeMux()
	s.register(mux)
	s.registerMCP(mux)
	mux.Handle("GET /", webHandler())
	// Rejects cross-site writes by Sec-Fetch-Site and Origin, on top of
	// SameSite cookies.
	return s.secure(http.NewCrossOriginProtection().Handler(mux))
}

// Spec returns the OpenAPI document.
func Spec() ([]byte, error) {
	s := &Server{}
	api := s.register(http.NewServeMux())
	return api.OpenAPI().YAML() //nolint:wrapcheck // the only caller prints it
}

func (s *Server) register(mux *http.ServeMux) huma.API {
	huma.DefaultArrayNullable = false
	c := huma.DefaultConfig("bgpexplorer", version.Version)
	c.CreateHooks = nil // No $schema fields in responses.
	c.DocsPath = ""     // The stock page loads scripts from a CDN.
	c.OpenAPIPath = "/api/v1/openapi"
	c.SchemasPath = ""
	c.RejectUnknownQueryParameters = true
	c.Info.Description = "Search live and historical BGP routes, explain path selection, and manage the VRF catalog. " +
		"Send an API key as a bearer token."
	c.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"key":     {Type: "http", Scheme: "bearer", Description: "API key"},
		"session": {Type: "apiKey", In: "cookie", Name: "bgpx_session", Description: "Set by signing in"},
	}
	api := humago.New(mux, c)
	api.UseMiddleware(s.observe, s.authorize(api))
	s.registerAuth(api)
	s.registerAccess(api, mux)
	s.registerSignIn(api)
	s.registerNetBox(api)
	s.registerTheme(api)
	s.registerRoutes(api)
	s.registerStream(api)
	s.registerVRFs(api)
	s.registerNeighbors(api)
	s.registerASNames(api)
	s.registerInsights(api)
	s.registerCommunities(api)
	s.registerMaintenance(api)
	s.registerNetwork(api)
	s.registerCollectors(api)
	s.registerAnalytics(api)
	s.registerAlerts(api)
	s.registerMonitors(api)
	s.registerAdmin(api)
	return api
}

const roleKey = "role"

// public marks the few operations that need no authentication.
const public auth.Role = "public"

// add registers an operation. Every one names the role it needs, so there is
// no way to forget the check.
func add[I, O any](api huma.API, role auth.Role, method, path, id, summary, tag string, h func(context.Context, *I) (*O, error)) {
	op := huma.Operation{
		OperationID: id, Method: method, Path: "/api/v1" + path, Summary: summary, Tags: []string{tag},
		Metadata: map[string]any{roleKey: role}, MaxBodyBytes: maxBody, BodyReadTimeout: 15 * time.Second,
		Errors: []int{http.StatusTooManyRequests},
	}
	if id == "load-public-as-names" || id == "load-public-communities" {
		op.MaxBodyBytes, op.BodyReadTimeout = maxListBody, 2*time.Minute
	}
	if role != public {
		op.Security = []map[string][]string{{"key": {}}, {"session": {}}}
		op.Errors = append(op.Errors, http.StatusUnauthorized, http.StatusForbidden)
		op.Description = "Requires the " + string(role) + " role."
	}
	huma.Register(api, op, h)
}

type ctxKey int

const (
	principalKey ctxKey = iota
	addressKey
	peerKey
	scopeKey
)

func caller(ctx context.Context) auth.Principal {
	p, _ := ctx.Value(principalKey).(auth.Principal)
	return p
}

func address(ctx context.Context) string {
	a, _ := ctx.Value(addressKey).(string)
	return a
}

// network is what limits count by. Whoever has one IPv6 address has all of the
// /64 around it.
func network(ctx context.Context) string {
	a, err := netip.ParseAddr(address(ctx))
	if err != nil || a.Unmap().Is4() {
		return address(ctx)
	}
	return netip.PrefixFrom(a.WithZone(""), 64).Masked().String()
}

func (s *Server) authorize(api huma.API) func(huma.Context, func(huma.Context)) {
	fail := func(c huma.Context, status int, msg string) { _ = huma.WriteErr(api, c, status, msg) }
	return func(c huma.Context, next func(huma.Context)) {
		need, ok := c.Operation().Metadata[roleKey].(auth.Role)
		if !ok {
			fail(c, http.StatusForbidden, "This operation is not available.")
			return
		}
		ctx := c.Context()
		if why := s.health.refuse(c.Operation().OperationID); why != "" {
			c.SetHeader("Retry-After", "5")
			fail(c, http.StatusServiceUnavailable, why)
			return
		}
		if need == public {
			if !s.requests.Allow("ip:" + network(ctx)) {
				c.SetHeader("Retry-After", "1")
				fail(c, http.StatusTooManyRequests, "Too many requests. Slow down and try again.")
				return
			}
			next(c)
			return
		}
		p, err := s.principal(c)
		if errors.Is(err, metastore.ErrNotFound) && c.Header("Authorization") == "" {
			p, err = auth.Principal{Name: "guest:" + network(ctx), Role: auth.Guest, Via: "guest"}, nil
		}
		if err == nil && (p.SSO || p.Via == "guest") {
			var v *scope
			if p, v, err = s.settle(ctx, p); v != nil {
				switch {
				case v.permits(c):
					need = p.Role
					c = huma.WithValue(c, scopeKey, v)
				case p.Via == "guest":
					err = metastore.ErrNotFound // Signing in may help.
				}
			}
		}
		if err != nil {
			if !errors.Is(err, metastore.ErrNotFound) {
				s.log.Error("could not authenticate", "error", err)
				fail(c, http.StatusServiceUnavailable, "The service is temporarily unavailable.")
				return
			}
			// Guessing tokens is hopeless, but it should not be free either.
			if !s.requests.Allow("ip:" + network(ctx)) {
				fail(c, http.StatusTooManyRequests, "Too many requests. Slow down and try again.")
				return
			}
			c.SetHeader("WWW-Authenticate", "Bearer")
			fail(c, http.StatusUnauthorized, "Sign in or send a valid API key.")
			return
		}
		if p.Role != need && !p.Role.Allows(need) {
			fail(c, http.StatusForbidden, "Your access does not include this. It needs the "+string(need)+" role.")
			return
		}
		if !s.requests.Allow(p.Name) {
			c.SetHeader("Retry-After", "1")
			fail(c, http.StatusTooManyRequests, "Too many requests. Slow down and try again.")
			return
		}
		slot, limit := p.Name, maxConcurrent
		if c.Operation().OperationID == streamID {
			slot, limit = "stream:"+p.Name, maxStreams
		}
		if !s.inFlight.enter(slot, limit) {
			c.SetHeader("Retry-After", "1")
			fail(c, http.StatusTooManyRequests, "Too many requests at the same time. Wait for some to finish.")
			return
		}
		defer s.inFlight.leave(slot)
		if p.Role == auth.Guest {
			slot, limit := "guests", maxGuests
			if c.Operation().OperationID == streamID {
				slot, limit = "stream:guests", maxGuestStreams
			}
			if !s.inFlight.enter(slot, limit) {
				c.SetHeader("Retry-After", "2")
				fail(c, http.StatusTooManyRequests, "Many people are looking right now. Try again in a moment.")
				return
			}
			defer s.inFlight.leave(slot)
		}
		next(huma.WithValue(c, principalKey, p))
	}
}

func (s *Server) cookieName() string {
	if s.cfg.PlainHTTP {
		return "bgpx_session"
	}
	return "__Host-bgpx_session" // Browsers then insist on Secure, no Domain and Path=/.
}

func (s *Server) token(c interface{ Header(string) string }) string {
	r := http.Request{Header: http.Header{"Cookie": {c.Header("Cookie")}}}
	if ck, err := r.Cookie(s.cookieName()); err == nil {
		return ck.Value
	}
	return ""
}

func (s *Server) principal(c huma.Context) (auth.Principal, error) {
	if h := c.Header("Authorization"); h != "" {
		scheme, key, _ := strings.Cut(h, " ")
		if !strings.EqualFold(scheme, "Bearer") {
			return auth.Principal{}, metastore.ErrNotFound
		}
		return s.auth.Key(c.Context(), strings.TrimSpace(key))
	}
	peer, _ := c.Context().Value(peerKey).(string)
	if at, err := netip.ParseAddrPort(peer); err == nil {
		id, named, err := s.cfg.Proxy.Identify(at.Addr(), c.Header)
		if err != nil {
			s.log.Warn("the proxy named somebody without access", "error", err)
			return auth.Principal{}, metastore.ErrNotFound
		}
		if named {
			return auth.Principal{Name: "sso:" + id.Name, Groups: id.Groups, SSO: true, Via: "proxy"}, nil
		}
	}
	t := s.token(c)
	if t == "" {
		return auth.Principal{}, metastore.ErrNotFound
	}
	return s.auth.Session(c.Context(), t)
}

func (s *Server) observe(c huma.Context, next func(huma.Context)) {
	start := time.Now()
	next(c)
	if c.Operation().OperationID == streamID {
		return // Its length says nothing about speed.
	}
	s.duration.WithLabelValues(c.Operation().OperationID, http.StatusText(c.Status())).Observe(time.Since(start).Seconds())
}

// failure maps an error to a response. Details of internal errors go to the
// log only.
func (s *Server) failure(ctx context.Context, err error) error {
	var q *search.Error
	var a *alert.Error
	var m *monitor.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &q):
		return huma.Error422UnprocessableEntity(q.Error())
	case errors.As(err, &a):
		return huma.Error422UnprocessableEntity(a.Error())
	case errors.As(err, &m):
		return huma.Error422UnprocessableEntity(m.Error())
	case errors.Is(err, alert.ErrNoKey):
		return huma.Error409Conflict("Alert destinations need BGPX_SECRET_KEY to be set on the server.")
	case errors.Is(err, alert.ErrNoKafka):
		return huma.Error409Conflict("Kafka needs BGPX_KAFKA_BROKERS to be set on the server.")
	case errors.Is(err, metastore.ErrInUse):
		return huma.Error409Conflict("A rule still uses this destination. Change or delete the rule first.")
	case errors.Is(err, metastore.ErrNotFound):
		return huma.Error404NotFound("Not found.")
	case errors.Is(err, metastore.ErrLastAdmin):
		return huma.Error409Conflict("At least one enabled administrator must remain.")
	case errors.Is(err, metastore.ErrConflict):
		return huma.Error409Conflict("Something with this name already exists.")
	case errors.Is(err, routestore.ErrQueryTooExpensive):
		return huma.Error422UnprocessableEntity("The search covers too much data. Add a prefix, a family or a shorter time range.")
	case errors.Is(err, routestore.ErrBadPattern):
		return huma.Error422UnprocessableEntity("The path expression is not a valid regular expression.")
	case errors.Is(err, routestore.ErrBadCursor):
		return huma.Error422UnprocessableEntity("The cursor is not valid. Start again without one.")
	case errors.Is(err, auth.ErrWeakPassword):
		return huma.Error422UnprocessableEntity("Use 12 to 256 characters, and leave out the username.")
	case errors.Is(err, routestore.ErrUnavailable):
		s.log.Error("route database unavailable", "error", err)
		return huma.Error503ServiceUnavailable(msgRoutesDown)
	case errors.Is(err, metastore.ErrUnavailable):
		s.log.Error("database unavailable", "error", err)
		return huma.Error503ServiceUnavailable(msgMetaDown)
	case errors.Is(err, context.Canceled):
		return huma.NewError(499, "The request was canceled.")
	case errors.Is(err, context.DeadlineExceeded):
		return huma.Error504GatewayTimeout("The request took too long. Narrow the search.")
	}
	s.log.Error("request failed", "error", err, "principal", caller(ctx).Name)
	return huma.Error500InternalServerError("Something failed on the server. The details are in its log.")
}

// audit records a change. The change itself has happened, so a failure to
// record it is logged rather than returned.
func (s *Server) audit(ctx context.Context, action, target string, detail map[string]any) {
	who := caller(ctx).Name
	if err := s.meta.Audit(context.WithoutCancel(ctx), who, action, target, address(ctx), detail); err != nil {
		s.log.Error("could not write audit log", "error", err, "actor", who, "action", action, "target", target)
	}
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	// Walk back from the nearest hop and stop at the first address that is not
	// one of our proxies. Anything further left is up to the client.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for {
		a, err := netip.ParseAddr(host)
		if err != nil || !slices.ContainsFunc(s.cfg.TrustedProxies, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) }) || len(hops) == 0 {
			return host
		}
		next := strings.TrimSpace(hops[len(hops)-1])
		if _, err := netip.ParseAddr(next); err != nil {
			return host
		}
		host, hops = next, hops[:len(hops)-1]
	}
}

func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; "+
			"connect-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if !s.cfg.PlainHTTP {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/mcp" {
			h.Set("Cache-Control", "no-store")
		}
		defer func() {
			if e := recover(); e != nil {
				if e == http.ErrAbortHandler { //nolint:errorlint // documented sentinel, compared by identity
					panic(e)
				}
				s.log.Error("handler panicked", "panic", e, "path", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		limit := requestTimeout
		if r.URL.Path == streamURL {
			limit = streamLife + time.Minute
		}
		ctx, cancel := context.WithTimeout(context.WithValue(context.WithValue(r.Context(), addressKey, s.clientIP(r)), peerKey, r.RemoteAddr), limit)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
