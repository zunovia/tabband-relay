// Package certs creates and loads the relay's self-signed TLS certificate and
// computes the public-key pin that phones use to recognise it.
//
// The pin is the SHA-256 of the certificate's SubjectPublicKeyInfo (DER),
// written as base64url without padding (43 characters). It depends on the key
// only, so reissuing the certificate with new SANs (a new LAN address) keeps
// the pin, and paired phones keep working.
package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	// CertFile and KeyFile are the file names inside the config folder.
	CertFile = "cert.pem"
	KeyFile  = "key.pem"
	// Validity is how long a new certificate lasts.
	Validity = 10 * 365 * 24 * time.Hour
	// LocalName is the DNS name always put in the SAN.
	LocalName = "studio-relay.local"
)

// Pin returns the pin of a certificate.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// PinFromPEM returns the pin of the first certificate in a PEM block.
func PinFromPEM(certPEM []byte) (string, error) {
	cert, err := parseCert(certPEM)
	if err != nil {
		return "", err
	}
	return Pin(cert), nil
}

func parseCert(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("certs: no CERTIFICATE block")
	}
	return x509.ParseCertificate(block.Bytes)
}

// NewKey creates an ECDSA P-256 key.
func NewKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// Issue signs a self-signed certificate for key, valid for ten years from now,
// with the given IPs and studio-relay.local in the SAN.
func Issue(key *ecdsa.PrivateKey, ips []net.IP, now time.Time) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "studio-relay"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(Validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{LocalName, "localhost"},
		IPAddresses:           append([]net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}, ips...),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// KeyPEM encodes a private key as PKCS#8 PEM.
func KeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// Generate makes a new key and certificate, returned as PEM.
func Generate(ips []net.IP, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := NewKey()
	if err != nil {
		return nil, nil, err
	}
	certPEM, err = Issue(key, ips, now)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err = KeyPEM(key)
	return certPEM, keyPEM, err
}

// Result is a loaded certificate with its pin.
type Result struct {
	Certificate tls.Certificate
	Pin         string
	Created     bool // a new key was made
	Reissued    bool // the certificate was signed again with the old key
}

// LoadOrCreate reads cert.pem and key.pem from dir. A missing pair is created.
// When the certificate has expired (or is about to) or lacks one of ips in its
// SAN, it is signed again with the same key so the pin stays the same.
func LoadOrCreate(dir string, ips []net.IP, now time.Time) (*Result, error) {
	certPath := filepath.Join(dir, CertFile)
	keyPath := filepath.Join(dir, KeyFile)
	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)

	if errors.Is(certErr, os.ErrNotExist) || errors.Is(keyErr, os.ErrNotExist) {
		key, err := NewKey()
		if err != nil {
			return nil, err
		}
		certPEM, err = Issue(key, ips, now)
		if err != nil {
			return nil, err
		}
		keyPEM, err = KeyPEM(key)
		if err != nil {
			return nil, err
		}
		if err := writeBoth(certPath, certPEM, keyPath, keyPEM); err != nil {
			return nil, err
		}
		return build(certPEM, keyPEM, true, false)
	}
	if certErr != nil {
		return nil, certErr
	}
	if keyErr != nil {
		return nil, keyErr
	}

	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, err
	}
	cert, err := parseCert(certPEM)
	if err != nil {
		return nil, err
	}
	if !samePublicKey(cert, key) {
		return nil, errors.New("certs: cert.pem and key.pem do not match (run `studio-relay reset`)")
	}
	reissued := false
	if needsReissue(cert, ips, now) {
		certPEM, err = Issue(key, ips, now)
		if err != nil {
			return nil, err
		}
		if err := writeFile(certPath, certPEM, 0o644); err != nil {
			return nil, err
		}
		reissued = true
	}
	return build(certPEM, keyPEM, false, reissued)
}

func build(certPEM, keyPEM []byte, created, reissued bool) (*Result, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	pin, err := PinFromPEM(certPEM)
	if err != nil {
		return nil, err
	}
	return &Result{Certificate: pair, Pin: pin, Created: created, Reissued: reissued}, nil
}

func parseKey(keyPEM []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("certs: no PEM block in key file")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("certs: key: %w", err)
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("certs: key is not ECDSA")
	}
	return ek, nil
}

func samePublicKey(cert *x509.Certificate, key *ecdsa.PrivateKey) bool {
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	return ok && pub.Equal(&key.PublicKey)
}

func needsReissue(cert *x509.Certificate, ips []net.IP, now time.Time) bool {
	if now.After(cert.NotAfter.Add(-30 * 24 * time.Hour)) {
		return true
	}
	for _, want := range ips {
		found := false
		for _, have := range cert.IPAddresses {
			if have.Equal(want) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func writeBoth(certPath string, certPEM []byte, keyPath string, keyPEM []byte) error {
	if err := mkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return err
	}
	// Key first: a cert without a key would be useless, a key without a cert is regenerated.
	if err := writeFile(keyPath, keyPEM, 0o600); err != nil {
		return err
	}
	return writeFile(certPath, certPEM, 0o644)
}

// writeFile and mkdirAll are variables only so that a test can see which
// permissions are asked for (Windows has no POSIX mode bits to read back).
var (
	writeFile = writeFileAtomic
	mkdirAll  = os.MkdirAll
)

// writeFileAtomic writes atomically (temp file then rename).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
