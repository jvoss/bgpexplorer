package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/jvoss/bgpexplorer/internal/version"
)

// Event is what a destination receives.
type Event struct {
	ID       string    `json:"id" doc:"Stable across retries"`
	Type     string    `json:"type"`
	Time     time.Time `json:"time"`
	Title    string    `json:"title"`
	Rule     string    `json:"rule"`
	Status   string    `json:"status" doc:"firing until resolved, or event for what just happens"`
	Severity string    `json:"severity"`
	About    string    `json:"about" doc:"Equal for all events about one thing"`
	Data     any       `json:"data"`
}

// States of what an event is about.
const (
	StatusFiring   = "firing"
	StatusResolved = "resolved"
	StatusEvent    = "event"
)

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// KafkaConfig says how to reach the brokers. It comes from the environment
// only; users pick topics, not hosts.
type KafkaConfig struct {
	Brokers  []string
	TLS      bool
	Username string
	Password string
	// Mechanism is plain, scram-sha-256 or scram-sha-512.
	Mechanism string
}

// Sender delivers events.
type Sender struct {
	allow []netip.Prefix
	open  *http.Client // Public addresses, and those allowed.
	inner *http.Client // Only allowed addresses.
	kafka *kgo.Client
}

// ErrNoKafka reports that no brokers are configured.
var ErrNoKafka = errors.New("no Kafka brokers are configured")

const sendTimeout = 15 * time.Second

// NewSender returns a sender. Webhooks reach only public addresses, plus those
// in allow, whatever a name resolves to.
func NewSender(allow []netip.Prefix, k KafkaConfig) (*Sender, error) {
	s := &Sender{allow: allow}
	s.open = client(func(a netip.Addr) bool { return public(a) || s.allowed(a) })
	s.inner = client(s.allowed)
	if len(k.Brokers) == 0 {
		return s, nil
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(k.Brokers...), kgo.ClientID("bgpexplorer"), kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.RecordDeliveryTimeout(sendTimeout), kgo.ProducerBatchCompression(kgo.ZstdCompression(), kgo.NoCompression()),
	}
	if k.TLS {
		opts = append(opts, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if k.Username != "" {
		switch k.Mechanism {
		case "plain":
			opts = append(opts, kgo.SASL(plain.Auth{User: k.Username, Pass: k.Password}.AsMechanism()))
		case "scram-sha-256":
			opts = append(opts, kgo.SASL(scram.Auth{User: k.Username, Pass: k.Password}.AsSha256Mechanism()))
		case "scram-sha-512", "":
			opts = append(opts, kgo.SASL(scram.Auth{User: k.Username, Pass: k.Password}.AsSha512Mechanism()))
		default:
			return nil, fmt.Errorf("unknown Kafka SASL mechanism %q", k.Mechanism)
		}
	}
	c, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("create Kafka client: %w", err)
	}
	s.kafka = c
	return s, nil
}

// Close releases connections.
func (s *Sender) Close() {
	if s.kafka != nil {
		s.kafka.Close()
	}
}

// HasKafka reports whether brokers are configured.
func (s *Sender) HasKafka() bool { return s.kafka != nil }

func (s *Sender) allowed(a netip.Addr) bool {
	return slices.ContainsFunc(s.allow, func(p netip.Prefix) bool { return p.Contains(a) })
}

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), // Embed IPv4 addresses.
}

func public(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate() && !slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(a) })
}

var errForbiddenAddress = errors.New("the address is not allowed; ask an operator of this server to add it to BGPX_WEBHOOK_ALLOW")

// client checks the address at connect time, after name resolution, so a name
// cannot change its answer between check and use.
func client(ok func(netip.Addr) bool) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !ok(ap.Addr().Unmap()) {
			return errForbiddenAddress
		}
		return nil
	}}
	return &http.Client{
		Timeout: sendTimeout,
		Transport: &http.Transport{
			Proxy: nil, DialContext: d.DialContext, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second,
			MaxIdleConns: 20, IdleConnTimeout: time.Minute, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Send delivers events in order. An error means that none or some arrived.
func (s *Sender) Send(ctx context.Context, kind string, t *Target, events []Event) error {
	ctx, cancel := context.WithTimeout(ctx, 2*sendTimeout)
	defer cancel()
	if kind == Kafka {
		return s.produce(ctx, t.Topic, events)
	}
	return s.post(ctx, t, events)
}

func (s *Sender) produce(ctx context.Context, topic string, events []Event) error {
	if s.kafka == nil {
		return ErrNoKafka
	}
	records := make([]*kgo.Record, len(events))
	for i := range events {
		b, err := json.Marshal(&events[i])
		if err != nil {
			return fmt.Errorf("encode event: %w", err)
		}
		records[i] = &kgo.Record{Topic: topic, Key: []byte(events[i].About), Value: b, Timestamp: events[i].Time,
			Headers: []kgo.RecordHeader{{Key: "type", Value: []byte(events[i].Type)}, {Key: "content-type", Value: []byte("application/json")}}}
	}
	if err := s.kafka.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return fmt.Errorf("publish to Kafka: %w", err)
	}
	return nil
}

// Sign computes the signature header of a webhook: an HMAC over the time and
// the body, so that a receiver can reject forged and replayed requests.
func Sign(secret string, at time.Time, payload []byte) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(payload)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

func (s *Sender) post(ctx context.Context, t *Target, events []Event) error {
	calls, err := t.calls(events)
	if err != nil {
		return err
	}
	for i := range calls {
		if err := s.call(ctx, t, &calls[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sender) call(ctx context.Context, t *Target, x *call) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.url, bytes.NewReader(x.body))
	if err != nil {
		return errors.New("the URL is not valid")
	}
	x.header(req.Header)
	req.Header.Set("User-Agent", "bgpexplorer/"+version.Version)
	req.Header.Set("X-Bgpx-Signature", Sign(t.Secret, time.Now(), x.body))
	c := s.open
	if req.URL.Scheme != "https" {
		c = s.inner // Unencrypted alerts stay on networks the operator chose.
	}
	resp, err := c.Do(req)
	if err != nil {
		return describe(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the webhook answered with status %d", resp.StatusCode)
	}
	return nil
}

// describe drops the URL that net/http puts in its errors; it may hold a token.
func describe(err error) error {
	var ne net.Error
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.Is(err, errForbiddenAddress):
		return errForbiddenAddress
	case errors.As(err, &ne) && ne.Timeout():
		return errors.New("the webhook did not answer in time")
	case errors.As(err, &dns):
		return errors.New("the webhook host name does not resolve")
	case errors.As(err, &cert):
		return errors.New("the webhook has no valid certificate")
	default:
		return errors.New("could not connect to the webhook")
	}
}
