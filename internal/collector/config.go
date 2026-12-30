package collector

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/osrg/gobgp/v4/pkg/packet/bgp"
	"gopkg.in/yaml.v3"

	"github.com/jvoss/bgpexplorer/internal/bgpdecode"
	"github.com/jvoss/bgpexplorer/internal/bmp"
	"github.com/jvoss/bgpexplorer/internal/join"
	"github.com/jvoss/bgpexplorer/internal/pki"
	"github.com/jvoss/bgpexplorer/internal/speaker"
)

const (
	defaultSpoolLimit = 10 << 30
	// Several full tables. Without a limit, a router that leaks without end
	// would take the collector's memory from everyone else.
	defaultMaxPrefixes = 5_000_000
)

// Config is the collector's YAML configuration.
type Config struct {
	ID       string `yaml:"id"`
	Location string `yaml:"location"`
	// Locations gives the source ranges of the routers at each place. The most
	// specific range wins, and a location set on a router beats them all.
	Locations map[string][]string `yaml:"locations"`

	Server struct {
		Address  string `yaml:"address"`
		CA       string `yaml:"ca"`
		Cert     string `yaml:"cert"`
		Key      string `yaml:"key"`
		Name     string `yaml:"name"`
		Insecure bool   `yaml:"insecure"`
		// Without certificates, the collector makes a key of its own, and an
		// administrator approves it. Fingerprint is that of the server's key. If it
		// is empty, the collector remembers the key of the server that approved it.
		Fingerprint string `yaml:"fingerprint"`
		// PassFile holds what lets it in without an administrator.
		PassFile string `yaml:"pass_file"`
	} `yaml:"server"`

	// Settle is for how long a table must be quiet until the router's word that
	// it is complete counts. Only tests change it.
	Settle time.Duration `yaml:"-"`

	Spool struct {
		Dir      string `yaml:"dir"`
		MaxBytes int64  `yaml:"max_bytes"`
	} `yaml:"spool"`

	Metrics struct {
		Listen string `yaml:"listen"`
	} `yaml:"metrics"`

	BGP struct {
		ASN         uint32     `yaml:"asn"`
		RouterID    string     `yaml:"router_id"`
		Listen      []string   `yaml:"listen"`
		MaxPrefixes int        `yaml:"max_prefixes"`
		Neighbors   []Neighbor `yaml:"neighbors"`
		// FlapLimit is how often one route may change per minute before its
		// changes are summed up. Below zero, every change is recorded.
		FlapLimit int `yaml:"flap_limit"`
	} `yaml:"bgp"`

	BMP struct {
		Listen  string      `yaml:"listen"`
		also    []string    // More addresses, from the server.
		Routers []BMPRouter `yaml:"routers"`
		// IdleTimeout closes sessions that stay silent. Set it only when the
		// routers send statistics reports, and to a few of their intervals.
		IdleTimeout time.Duration `yaml:"idle_timeout"`
	} `yaml:"bmp"`
}

// Neighbor is a BGP peer in the YAML file.
type Neighbor struct {
	Name         string        `yaml:"name"`
	Address      string        `yaml:"address"` // An address, or a prefix for dynamic peers.
	ASN          uint32        `yaml:"asn"`
	LocalASN     uint32        `yaml:"local_asn"`
	PasswordFile string        `yaml:"password_file"`
	password     string        // From the server.
	Families     []string      `yaml:"families"`
	Location     string        `yaml:"location"`  // Where the router stands. Several can share one.
	Addresses    []string      `yaml:"addresses"` // Loopbacks and other addresses the router uses as next hop.
	AddPath      bool          `yaml:"add_path"`
	HoldTime     time.Duration `yaml:"hold_time"`
	Connect      bool          `yaml:"connect"`
	Port         uint16        `yaml:"port"`
	TTLSecurity  uint8         `yaml:"ttl_security"`
}

// BMPRouter admits a router to the BMP station.
type BMPRouter struct {
	Name      string   `yaml:"name"`
	Address   string   `yaml:"address"`
	Location  string   `yaml:"location"`
	Addresses []string `yaml:"addresses"`
	// PasswordFile holds a TCP MD5 password, for routers that can sign BMP.
	PasswordFile string `yaml:"password_file"`
	password     string // From the server.
}

// LoadConfig reads and validates a configuration file. Unknown keys are
// errors, so a typo cannot quietly disable a setting.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // operator-supplied path
	if err != nil {
		return nil, fmt.Errorf("read configuration: %w", err)
	}
	c := &Config{Settle: DefaultSettle}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration %s: %w", path, err)
	}
	return c, nil
}

func (c *Config) validate() error {
	if c.Server.Address == "" {
		return errors.New("server.address is required")
	}
	if c.joins() {
		if _, _, err := net.SplitHostPort(c.Server.Address); err != nil {
			return errors.New("the address of the server needs a port, such as bgp.example.net:7443")
		}
		if c.Server.Fingerprint != "" && !pki.IsFingerprint(c.Server.Fingerprint) {
			return errors.New("the server's key must look like SHA256:… as shown under Collectors")
		}
	} else if c.Server.Fingerprint != "" || c.Server.PassFile != "" {
		return errors.New("server.fingerprint and server.pass_file are for collectors without certificates")
	}
	if !join.IDPattern.MatchString(c.ID) && (c.ID != "" || !c.joins() || c.Server.PassFile != "") {
		return errors.New("id must be 1 to 63 lowercase letters, digits, dots or dashes")
	}
	if !c.joins() && !c.Server.Insecure && (c.Server.CA == "" || c.Server.Cert == "" || c.Server.Key == "") {
		return errors.New("server.ca, server.cert and server.key are required")
	}
	if c.Spool.Dir == "" {
		return errors.New("spool.dir is required")
	}
	if c.Spool.MaxBytes == 0 {
		c.Spool.MaxBytes = defaultSpoolLimit
	}
	if c.BGP.MaxPrefixes == 0 {
		c.BGP.MaxPrefixes = defaultMaxPrefixes
	}
	if c.BGP.FlapLimit == 0 {
		c.BGP.FlapLimit = DefaultFlapLimit
	}
	if !c.speaks() && c.BMP.Listen == "" && !c.joins() {
		return errors.New("configure bgp.asn, bmp.listen, or both")
	}
	if c.speaks() {
		sc, err := c.Speaker()
		if err != nil {
			return err
		}
		if err := sc.Validate(); err != nil {
			return fmt.Errorf("bgp: %w", err)
		}
	}
	_, err := c.BMPRouters()
	return err
}

// joins tells whether the collector joins with a key of its own.
func (c *Config) joins() bool {
	return c.Server.CA == "" && c.Server.Cert == "" && c.Server.Key == "" && !c.Server.Insecure
}

// madeUp is a host name that a container got from its own ID. Nobody would
// recognize it.
var madeUp = regexp.MustCompile(`^[0-9a-f]{12}$`)

// NameOf makes the name of a machine into one that a collector can ask for.
func NameOf(host string) string {
	name := strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' {
			return r
		}
		return '-'
	}, strings.ToLower(host)), ".-")
	if madeUp.MatchString(name) || !join.IDPattern.MatchString(name) {
		return ""
	}
	return name
}

// alone tells whether the file says what the collector does. If not, the
// server does.
func (c *Config) alone() bool { return c.speaks() || c.BMP.Listen != "" }

// FromEnv makes a configuration for a collector without a file, that gets
// everything else from the server. It returns nil if BGPX_SERVER is not set.
func FromEnv(get func(string) string) (*Config, error) {
	host, _ := os.Hostname()
	c := &Config{ID: cmp.Or(get("BGPX_COLLECTOR_NAME"), NameOf(host)), Settle: DefaultSettle}
	if c.Server.Address = get("BGPX_SERVER"); c.Server.Address == "" {
		return nil, nil //nolint:nilnil // documented
	}
	c.Server.Fingerprint = get("BGPX_SERVER_KEY")
	c.Spool.Dir = cmp.Or(get("BGPX_DATA_DIR"), "/var/lib/bgpx")
	c.Metrics.Listen = cmp.Or(get("BGPX_METRICS_LISTEN"), "127.0.0.1:9101")
	if c.Metrics.Listen == "off" {
		c.Metrics.Listen = ""
	}
	if gb := get("BGPX_SPOOL_MAX_GB"); gb != "" {
		n, err := strconv.ParseInt(gb, 10, 32)
		if err != nil || n < 1 {
			return nil, errors.New("BGPX_SPOOL_MAX_GB must be a whole number of at least 1")
		}
		c.Spool.MaxBytes = n << 30
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("invalid settings: %w", err)
	}
	return c, nil
}

func (c *Config) speaks() bool { return c.BGP.ASN != 0 || len(c.BGP.Neighbors) > 0 }

// Speaker converts the BGP section, reading password files.
func (c *Config) Speaker() (speaker.Config, error) {
	sc := speaker.Config{ASN: c.BGP.ASN}
	var err error
	if sc.RouterID, err = netip.ParseAddr(c.BGP.RouterID); err != nil {
		return sc, fmt.Errorf("bgp.router_id: %w", err)
	}
	listen := c.BGP.Listen
	if len(listen) == 0 {
		listen = []string{"0.0.0.0:179", "[::]:179"}
	}
	for _, l := range listen {
		ap, err := netip.ParseAddrPort(l)
		if err != nil {
			return sc, fmt.Errorf("bgp.listen: %w", err)
		}
		sc.Listen = append(sc.Listen, ap)
	}
	places, err := c.places()
	if err != nil {
		return sc, err
	}
	for _, n := range c.BGP.Neighbors {
		sn, err := n.convert()
		if err != nil {
			return sc, fmt.Errorf("neighbor %s: %w", n.Address, err)
		}
		sn.Places = places
		sc.Neighbors = append(sc.Neighbors, sn)
	}
	return sc, nil
}

func (n *Neighbor) convert() (speaker.Neighbor, error) {
	out := speaker.Neighbor{Location: n.Location,
		Name: n.Name, ASN: n.ASN, LocalASN: n.LocalASN, AddPath: n.AddPath, HoldTime: n.HoldTime,
		Connect: n.Connect, Port: n.Port, TTLSecurity: n.TTLSecurity,
	}
	var err error
	if out.Prefix, err = parsePrefix(n.Address); err != nil {
		return out, err
	}
	if out.Addresses, err = parseAddresses(n.Addresses); err != nil {
		return out, err
	}
	if out.Password, err = sessionPassword(n.PasswordFile, n.password); err != nil {
		return out, err
	}
	names := n.Families
	if len(names) == 0 {
		names = bgpdecode.AllFamilies()
	}
	out.Families = make([]bgp.Family, len(names))
	for i, name := range names {
		if out.Families[i], err = bgpdecode.ParseFamily(name); err != nil {
			return out, fmt.Errorf("families: %w", err)
		}
	}
	return out, nil
}

func sessionPassword(file, managed string) (string, error) {
	if managed != "" || file == "" {
		return managed, nil
	}
	b, err := os.ReadFile(file) //nolint:gosec // operator-supplied path
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	password := strings.TrimSpace(string(b))
	if password == "" {
		return "", fmt.Errorf("password file %s is empty", file)
	}
	return password, nil
}

func (c *Config) places() (speaker.Places, error) {
	out := speaker.Places{}
	for name, ranges := range c.Locations {
		if strings.TrimSpace(name) == "" {
			return nil, errors.New("locations: a location needs a name")
		}
		for _, r := range ranges {
			p, err := parsePrefix(r)
			if err != nil {
				return nil, fmt.Errorf("location %s: %w", name, err)
			}
			if other, taken := out[p]; taken && other != name {
				return nil, fmt.Errorf("locations %s and %s both have %s", min(name, other), max(name, other), p)
			}
			out[p] = name
		}
	}
	return out, nil
}

// BMPRouters converts the BMP admission list.
func (c *Config) BMPRouters() ([]bmp.Router, error) {
	places, err := c.places()
	if err != nil {
		return nil, err
	}
	out := make([]bmp.Router, 0, len(c.BMP.Routers))
	seen := map[netip.Prefix]bool{}
	for _, r := range c.BMP.Routers {
		p, err := parsePrefix(r.Address)
		if err != nil {
			return nil, fmt.Errorf("bmp router %s: %w", r.Address, err)
		}
		as, err := parseAddresses(r.Addresses)
		if err != nil {
			return nil, fmt.Errorf("bmp router %s: %w", r.Address, err)
		}
		password, err := sessionPassword(r.PasswordFile, r.password)
		if err == nil && len(password) > speaker.MaxPassword {
			err = fmt.Errorf("the password is longer than %d bytes", speaker.MaxPassword)
		}
		if err != nil {
			return nil, fmt.Errorf("bmp router %s: %w", r.Address, err)
		}
		if seen[p] {
			return nil, fmt.Errorf("bmp router %s is there twice", r.Address)
		}
		seen[p] = true
		out = append(out, bmp.Router{Password: password, Name: r.Name, Location: r.Location, Places: places, Prefix: p, Addresses: as})
	}
	return out, nil
}

func parseAddresses(list []string) ([]netip.Addr, error) {
	out := make([]netip.Addr, len(list))
	for i, s := range list {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("addresses: %w", err)
		}
		out[i] = a
	}
	return out, nil
}

func parsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return p, fmt.Errorf("parse prefix: %w", err)
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("parse address: %w", err)
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}
