// Package pki issues and loads the certificates that authenticate collectors.
//
// The certificate's common name is the collector's identity. The server
// refuses a stream whose hello names a different collector, so one stolen
// certificate cannot write another collector's routes.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	caValidity   = 10 * 365 * 24 * time.Hour
	leafValidity = 397 * 24 * time.Hour
	clockSkew    = 5 * time.Minute
)

// InitCA writes ca.crt and ca.key to dir. It refuses to replace a CA.
func InitCA(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "ca.key")); err == nil {
		return errors.New("a CA already exists in this directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}
	tmpl, err := template("bgpexplorer collector CA", caValidity)
	if err != nil {
		return err
	}
	tmpl.IsCA = true
	tmpl.BasicConstraintsValid = true
	tmpl.MaxPathLenZero = true
	tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	return write(dir, "ca", tmpl, tmpl, key, key)
}

// Issue writes name.crt and name.key, signed by the CA in dir. With hosts it
// issues a server certificate, otherwise a collector certificate.
func Issue(dir, name string, hosts []string) error {
	if name == "ca" || name != filepath.Base(name) || name == "" || name[0] == '.' {
		return fmt.Errorf("invalid certificate name %q", name)
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if err != nil {
		return fmt.Errorf("load CA: %w", err)
	}
	caKey, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return errors.New("CA key is not ECDSA")
	}
	tmpl, err := template(name, leafValidity)
	if err != nil {
		return err
	}
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	if len(hosts) > 0 {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	return write(dir, name, tmpl, pair.Leaf, key, caKey)
}

func template(cn string, validity time.Duration) (*x509.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	now := time.Now()
	return &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: now.Add(-clockSkew), NotAfter: now.Add(validity),
	}, nil
}

func write(dir, name string, tmpl, parent *x509.Certificate, key, signer *ecdsa.PrivateKey) error {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		return fmt.Errorf("sign certificate: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("encode key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, name+".key"), keyPEM, 0o600); err != nil {
		return fmt.Errorf("write key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, name+".crt"), certPEM, 0o644); err != nil { //nolint:gosec // certificates are public
		return fmt.Errorf("write certificate: %w", err)
	}
	return nil
}

// KeyPair is a certificate that is read again when its files change, so that a
// renewed one is used without a restart.
type KeyPair struct {
	cert, key string
	mu        sync.Mutex
	pair      *tls.Certificate
	seen      [2]time.Time
}

// NewKeyPair reads a certificate and its key.
func NewKeyPair(cert, key string) (*KeyPair, error) {
	k := &KeyPair{cert: cert, key: key}
	if err := k.read(); err != nil {
		return nil, err
	}
	return k, nil
}

func (k *KeyPair) read() error {
	var now [2]time.Time
	for i, f := range []string{k.cert, k.key} {
		st, err := os.Stat(f)
		if err != nil {
			return fmt.Errorf("find key pair: %w", err)
		}
		now[i] = st.ModTime()
	}
	if k.pair != nil && now == k.seen {
		return nil
	}
	pair, err := tls.LoadX509KeyPair(k.cert, k.key)
	if err != nil {
		return fmt.Errorf("load key pair: %w", err)
	}
	k.pair, k.seen = &pair, now
	return nil
}

// Current returns the newest certificate that works. While files are being
// replaced they may not match, and the one before stays in use.
func (k *KeyPair) Current() *tls.Certificate {
	k.mu.Lock()
	defer k.mu.Unlock()
	_ = k.read()
	return k.pair
}

// ForServer and ForClient fit the fields of tls.Config.
func (k *KeyPair) ForServer(*tls.ClientHelloInfo) (*tls.Certificate, error) { return k.Current(), nil }

// ForClient is what a client shows to a server that asks.
func (k *KeyPair) ForClient(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return k.Current(), nil
}

func load(ca, cert, key string) (*x509.CertPool, *KeyPair, error) {
	pemData, err := os.ReadFile(ca) //nolint:gosec // operator-supplied path
	if err != nil {
		return nil, nil, fmt.Errorf("read CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, nil, fmt.Errorf("no certificate found in %s", ca)
	}
	pair, err := NewKeyPair(cert, key)
	if err != nil {
		return nil, nil, err
	}
	return pool, pair, nil
}

// ClientTLS builds the collector side of the mutual TLS connection.
func ClientTLS(ca, cert, key, serverName string) (*tls.Config, error) {
	pool, pair, err := load(ca, cert, key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, GetClientCertificate: pair.ForClient, ServerName: serverName,
	}, nil
}

// ServerTLS builds the ingest side, which requires a collector certificate.
func ServerTLS(ca, cert, key string) (*tls.Config, error) {
	pool, pair, err := load(ca, cert, key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, ClientCAs: pool, GetCertificate: pair.ForServer,
		ClientAuth: tls.RequireAndVerifyClientCert,
	}, nil
}
