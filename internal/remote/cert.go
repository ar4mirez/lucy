package remote

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

// CertValidity is how long a certificate the daemon makes is valid.
const CertValidity = 2 * 365 * 24 * time.Hour

const (
	certFile = "cert.pem"
	keyFile  = "key.pem"
)

// Cert is the remote transport's certificate and the fingerprint devices pin.
type Cert struct {
	TLS         tls.Certificate
	Fingerprint string // "sha256:" and the hex SHA-256 of the certificate's DER
	NotAfter    time.Time
}

// Fingerprint is a certificate's pinned identity: "sha256:" and the hex SHA-256 of its DER.
func Fingerprint(der []byte) string {
	d := sha256.Sum256(der)
	return "sha256:" + hex.EncodeToString(d[:])
}

// LoadOrCreate returns the certificate kept in dir (lucy's data directory's remote/), making a
// self-signed ECDSA P-256 one for ips when there is none. The directory is made 0700 and must not
// be readable by others; the key is written 0600 and never replaced, so the fingerprint devices
// pinned stays valid until the owner removes the files.
func LoadOrCreate(dir string, ips []netip.Addr, now time.Time) (Cert, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Cert{}, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return Cert{}, err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return Cert{}, fmt.Errorf("remote: %s must be a directory only you can read (0700)", dir)
	}
	certPath, keyPath := filepath.Join(dir, certFile), filepath.Join(dir, keyFile)
	certPEM, cerr := os.ReadFile(certPath) // #nosec G304 -- lucy's own data directory
	keyPEM, kerr := os.ReadFile(keyPath)   // #nosec G304 -- lucy's own data directory
	switch {
	case cerr == nil && kerr == nil:
		return parse(certPEM, keyPEM)
	case !errors.Is(cerr, fs.ErrNotExist) || !errors.Is(kerr, fs.ErrNotExist):
		return Cert{}, fmt.Errorf("remote: %s holds only part of a certificate; remove %s and %s to make a new one", dir, certFile, keyFile)
	}
	certPEM, keyPEM, err = create(ips, now)
	if err != nil {
		return Cert{}, err
	}
	if err := writeNew(keyPath, keyPEM); err != nil {
		return Cert{}, err
	}
	if err := writeNew(certPath, certPEM); err != nil {
		return Cert{}, err
	}
	return parse(certPEM, keyPEM)
}

func create(ips []netip.Addr, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "lucy daemon"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(CertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	for _, ip := range ips {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(ip.Unmap().AsSlice()))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}), nil
}

// writeNew creates path with data, 0600, refusing to follow or replace anything already there.
func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- lucy's own data directory
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close() // the write error is the one to report
		return err
	}
	return f.Close()
}

func parse(certPEM, keyPEM []byte) (Cert, error) {
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return Cert{}, fmt.Errorf("remote: the kept certificate does not load: %w", err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return Cert{}, err
	}
	c.Leaf = leaf
	return Cert{TLS: c, Fingerprint: Fingerprint(c.Certificate[0]), NotAfter: leaf.NotAfter}, nil
}
