// Package server wires the API, ingest and periodic jobs into one process.
package server

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/api"
	"github.com/jvoss/bgpexplorer/internal/detect"
	"github.com/jvoss/bgpexplorer/internal/routestore"
	"github.com/jvoss/bgpexplorer/internal/rtarget"
	"github.com/jvoss/bgpexplorer/internal/sso"
)

// Parts of the server that can run in separate processes.
const (
	RoleAPI    = "api"
	RoleIngest = "ingest"
	RoleJobs   = "jobs"
)

// Config comes from the environment.
type Config struct {
	Roles      []string
	ClickHouse string
	Postgres   string
	Retention  routestore.Retention

	HTTPListen     string
	TLSCert        string
	TLSKey         string
	PlainHTTP      bool
	TrustedProxies []netip.Prefix

	IngestListen   string
	IngestCA       string
	IngestCert     string
	IngestKey      string
	IngestInsecure bool
	HoldRoutes     time.Duration // How long routes stay after a session has ended.

	MetricsListen     string
	RPKISource        string
	RPKIRefresh       time.Duration
	ASNamesSource     string
	CommunitiesSource string   // What communities of other networks mean.
	UnassignedSources []string // Lists of address space that nobody was given.
	Detect            detect.Config

	SSO            *sso.Config // Nil without a provider.
	ProxyAuth      *sso.Proxy
	SSORoles       sso.Roles
	Passwords      *bool  // Nil leaves it to administrators.
	AdminUser      string // The first administrator, made while there are no accounts.
	AdminPassword  string
	LastingKeys    bool // Allows API keys that never expire.
	PersonalKeys   bool
	NoMCP          bool
	ServerAddress  string // Where collectors reach the server.
	AddressGuessed bool   // It was worked out from the address of the site.
	Image          string // Of the collector, for the command that the interface shows.
	KeyPauseDays   int    // After which personal keys of an identity provider's people pause. Zero never pauses them.
	Settings       []api.Setting
	AuditDays      int
	UnusedDays     int // After which accounts of an identity provider are forgotten.

	SecretKey    string // Encrypts alert destinations.
	WebhookAllow []netip.Prefix
	Kafka        alert.KafkaConfig
}

// reader collects every problem, so that one start shows them all.
type reader struct {
	get  func(string) string
	errs []error
	seen []api.Setting
}

// secrets are never shown, not even to administrators.
var secrets = []string{"CLICKHOUSE_DSN", "POSTGRES_DSN", "SECRET_KEY", "OIDC_CLIENT_SECRET", "KAFKA_PASSWORD", "ADMIN_PASSWORD"}

func (r *reader) str(key, def string) string {
	v := r.read(key, def)
	s := api.Setting{Name: "BGPX_" + key, Set: r.get("BGPX_"+key) != "" || r.get("BGPX_"+key+"_FILE") != "", Secret: slices.Contains(secrets, key)}
	if !s.Secret {
		s.Value = v
	}
	if !slices.ContainsFunc(r.seen, func(x api.Setting) bool { return x.Name == s.Name }) {
		r.seen = append(r.seen, s)
	}
	return v
}

func (r *reader) read(key, def string) string {
	v := r.get("BGPX_" + key)
	if v != "" {
		return v
	}
	path := r.get("BGPX_" + key + "_FILE") // Container secrets are files.
	if path == "" {
		return def
	}
	b, err := os.ReadFile(path) //nolint:gosec // operator-supplied path
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("BGPX_%s_FILE: %w", key, err))
	}
	return strings.TrimSpace(string(b))
}

func (r *reader) need(key string) string {
	v := r.str(key, "")
	if v == "" {
		r.errs = append(r.errs, fmt.Errorf("BGPX_%s is required", key))
	}
	return v
}

// The address becomes part of a command that people paste into a shell.
var hostPort = regexp.MustCompile(`^(\[[0-9a-fA-F:.]+\]|[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?):([0-9]{1,5})$`)

// serverAddress is one address for the whole site. Without the setting, the
// name of the web interface is the best guess.
func (r *reader) serverAddress(c *Config) {
	c.ServerAddress = r.str("SERVER_ADDRESS", "")
	if c.ServerAddress != "" {
		if m := hostPort.FindStringSubmatch(c.ServerAddress); m == nil || !validPort(m[3]) {
			r.errs = append(r.errs, errors.New("BGPX_SERVER_ADDRESS must be a name or an IP address with a port, such as bgp.example.net:7443"))
		}
		return
	}
	c.AddressGuessed = true
	u, err := url.Parse(r.str("PUBLIC_URL", ""))
	_, port, perr := net.SplitHostPort(c.IngestListen)
	if err != nil || perr != nil || u.Hostname() == "" {
		return
	}
	if a := net.JoinHostPort(u.Hostname(), port); hostPort.MatchString(a) {
		c.ServerAddress = a
	}
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n < 65536
}

func (r *reader) flag(key string) bool {
	b, err := strconv.ParseBool(r.str(key, "false"))
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("BGPX_%s must be true or false", key))
	}
	return b
}

func (r *reader) number(key string, def, low, high int) int {
	n, err := strconv.Atoi(r.str(key, strconv.Itoa(def)))
	if err != nil || n < low || n > high {
		r.errs = append(r.errs, fmt.Errorf("BGPX_%s must be a number from %d to %d", key, low, high))
		return def
	}
	return n
}

func (r *reader) list(key, def string) []string {
	var out []string
	for _, v := range strings.Split(r.str(key, def), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (r *reader) prefixes(key string) []netip.Prefix {
	list := r.list(key, "")
	out := make([]netip.Prefix, 0, len(list))
	for _, p := range list {
		x, err := netip.ParsePrefix(p)
		if err != nil {
			r.errs = append(r.errs, fmt.Errorf("BGPX_%s: %w", key, err))
		}
		out = append(out, x)
	}
	return out
}

// sso reads the ways to sign in besides local accounts.
func (r *reader) sso(c *Config) {
	fault := func(err error) {
		if err != nil {
			r.errs = append(r.errs, err)
		}
	}
	c.SSORoles = sso.Roles{Viewers: r.list("SSO_VIEWERS", ""), Operators: r.list("SSO_OPERATORS", ""), Admins: r.list("SSO_ADMINS", "")}
	c.AdminUser, c.AdminPassword = r.str("ADMIN_USER", "admin"), r.str("ADMIN_PASSWORD", "")
	if issuer := r.str("OIDC_ISSUER", ""); issuer != "" {
		c.SSO = &sso.Config{Issuer: issuer, ClientID: r.str("OIDC_CLIENT_ID", ""), ClientSecret: r.str("OIDC_CLIENT_SECRET", ""), PublicURL: r.str("PUBLIC_URL", ""),
			Label: r.str("OIDC_NAME", "single sign-on"), Scopes: r.list("OIDC_SCOPES", "profile,email,groups"),
			NameClaim: r.str("OIDC_NAME_CLAIM", "preferred_username"), GroupsClaim: r.str("OIDC_GROUPS_CLAIM", "groups")}
		fault(c.SSO.Check())
	}
	if h := r.str("PROXY_AUTH_USER_HEADER", ""); h != "" {
		c.ProxyAuth = &sso.Proxy{UserHeader: h, GroupsHeader: r.str("PROXY_AUTH_GROUPS_HEADER", ""), From: r.prefixes("PROXY_AUTH_FROM")}
		fault(c.ProxyAuth.Check())
	}
	c.LastingKeys = r.flag("API_KEYS_WITHOUT_EXPIRY")
	c.PersonalKeys = !r.flag("DISABLE_PERSONAL_API_KEYS")
	c.NoMCP = r.flag("DISABLE_MCP")
	c.KeyPauseDays = r.number("API_KEYS_PAUSE_DAYS", 0, 0, 3650)
	c.AuditDays, c.UnusedDays = r.number("AUDIT_RETENTION_DAYS", 400, 1, 3650), r.number("SSO_FORGET_DAYS", 180, 1, 3650)
	if r.str("DISABLE_PASSWORD_LOGIN", "") != "" {
		on := !r.flag("DISABLE_PASSWORD_LOGIN")
		c.Passwords = &on
	}
	if c.Passwords != nil && !*c.Passwords && c.SSO == nil && c.ProxyAuth == nil {
		fault(errors.New("BGPX_DISABLE_PASSWORD_LOGIN needs another way to sign in: set BGPX_OIDC_ISSUER or BGPX_PROXY_AUTH_USER_HEADER"))
	}
}

// LoadConfig reads and checks the environment.
func LoadConfig(get func(string) string) (*Config, error) {
	r := &reader{get: get}
	c := &Config{
		Roles:      r.list("ROLES", "api,ingest,jobs"),
		ClickHouse: r.need("CLICKHOUSE_DSN"),
		Postgres:   r.need("POSTGRES_DSN"),
		Retention: routestore.Retention{
			Days:           r.number("RETENTION_DAYS", 90, 1, 3650),
			DailySnapshots: r.number("SNAPSHOT_DAILY_DAYS", 7, 1, 3650),
			PublicDays:     r.number("PUBLIC_RETENTION_DAYS", 90, 1, 3650),
			StatsDays:      r.number("STATS_RETENTION_DAYS", 730, 1, 3650),
			MaxBytes:       uint64(r.number("HISTORY_MAX_GB", 0, 0, 1<<20)) << 30, //nolint:gosec // not negative
		},

		HTTPListen: r.str("HTTP_LISTEN", ":8080"),
		TLSCert:    r.str("TLS_CERT", ""),
		TLSKey:     r.str("TLS_KEY", ""),
		// Behind a proxy that ends TLS, browsers still see HTTPS.
		PlainHTTP: r.flag("ALLOW_PLAIN_HTTP") && !strings.HasPrefix(strings.ToLower(r.str("PUBLIC_URL", "")), "https://"),

		IngestListen:   r.str("INGEST_LISTEN", ":7443"),
		IngestCA:       r.str("INGEST_CA", ""),
		IngestCert:     r.str("INGEST_CERT", ""),
		IngestKey:      r.str("INGEST_KEY", ""),
		IngestInsecure: r.flag("INGEST_ALLOW_INSECURE"),
		HoldRoutes:     time.Duration(r.number("HOLD_ROUTES_MINUTES", 5, 0, 60)) * time.Minute,

		MetricsListen:     r.str("METRICS_LISTEN", defaultMetrics),
		RPKISource:        r.str("RPKI_SOURCE", ""),
		ASNamesSource:     r.str("AS_NAMES_SOURCE", ""),
		CommunitiesSource: r.str("COMMUNITIES_SOURCE", ""),
		UnassignedSources: r.list("UNASSIGNED_SPACE_SOURCES", ""),
		RPKIRefresh:       time.Duration(r.number("RPKI_REFRESH_MINUTES", 20, 5, 1440)) * time.Minute,
		Detect:            detect.DefaultConfig(),
	}
	for _, role := range c.Roles {
		if !slices.Contains([]string{RoleAPI, RoleIngest, RoleJobs}, role) {
			r.errs = append(r.errs, fmt.Errorf("BGPX_ROLES: unknown role %q", role))
		}
	}
	if len(c.Roles) == 0 {
		r.errs = append(r.errs, errors.New("BGPX_ROLES must name at least one role"))
	}
	c.TrustedProxies = r.prefixes("TRUSTED_PROXIES")
	c.WebhookAllow = r.prefixes("WEBHOOK_ALLOW")
	c.SecretKey = r.str("SECRET_KEY", "")
	c.Image = r.str("COLLECTOR_IMAGE", "")
	if strings.ContainsFunc(c.Image, func(x rune) bool { return x <= ' ' || strings.ContainsRune("\"'`$;&|<>()\\", x) }) {
		r.errs = append(r.errs, errors.New("BGPX_COLLECTOR_IMAGE must be the name of a container image"))
	}
	r.serverAddress(c)
	c.Kafka = alert.KafkaConfig{
		Brokers: r.list("KAFKA_BROKERS", ""), TLS: r.flag("KAFKA_TLS"),
		Username: r.str("KAFKA_USERNAME", ""), Password: r.str("KAFKA_PASSWORD", ""), Mechanism: r.str("KAFKA_MECHANISM", ""),
	}
	r.sso(c)
	if (c.TLSCert == "") != (c.TLSKey == "") {
		r.errs = append(r.errs, errors.New("BGPX_TLS_CERT and BGPX_TLS_KEY belong together"))
	}
	if certs := []bool{c.IngestCA != "", c.IngestCert != "", c.IngestKey != ""}; c.has(RoleIngest) && !c.IngestInsecure && slices.Contains(certs, false) {
		switch {
		case slices.Contains(certs, true):
			r.errs = append(r.errs, errors.New("BGPX_INGEST_CA, BGPX_INGEST_CERT and BGPX_INGEST_KEY belong together"))
		case c.SecretKey == "":
			r.errs = append(r.errs, errors.New("the ingest role needs BGPX_SECRET_KEY, so that collectors can join, or certificates for them in BGPX_INGEST_CA, BGPX_INGEST_CERT and BGPX_INGEST_KEY"))
		}
	}
	c.Detect.FlapChanges = uint64(r.number("FLAP_CHANGES", 10, 3, 1000000))              //nolint:gosec // range checked
	c.Detect.StormPerMinute = float64(r.number("STORM_PER_MINUTE", 1000, 1, 1000000000)) // Below this, activity is never a storm.
	if as := r.list("TRANSIT_FREE_ASNS", ""); len(as) > 0 {
		c.Detect.TransitFree = nil
		for _, a := range as {
			n, err := rtarget.ParseASN(a)
			if err != nil {
				r.errs = append(r.errs, fmt.Errorf("BGPX_TRANSIT_FREE_ASNS: %w", err))
			}
			c.Detect.TransitFree = append(c.Detect.TransitFree, n)
		}
	}
	slices.SortFunc(r.seen, func(a, b api.Setting) int { return strings.Compare(a.Name, b.Name) })
	c.Settings = r.seen
	return c, errors.Join(r.errs...)
}

func (c *Config) has(role string) bool { return slices.Contains(c.Roles, role) }

const defaultMetrics = "127.0.0.1:9100"
