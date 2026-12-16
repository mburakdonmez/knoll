package engine

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// TLS file names. The client files use the DOCKER_CERT_PATH layout.
const (
	tlsCA         = "ca.pem"
	tlsClientCert = "cert.pem"
	tlsClientKey  = "key.pem"
	tlsServerCert = "server-cert.pem"
	tlsServerKey  = "server-key.pem"
)

// ensureTLS creates a CA, a server certificate for 127.0.0.1 and localhost,
// and a client certificate in dir, unless all files exist. Keys are 0600.
func ensureTLS(dir string) error {
	all := true
	for _, n := range []string{tlsCA, tlsClientCert, tlsClientKey, tlsServerCert, tlsServerKey} {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			all = false
		}
	}
	if all {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	now := time.Now().Add(-time.Hour)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "Knoll engine CA"},
		NotBefore:             now,
		NotAfter:              now.AddDate(20, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return err
	}
	issue := func(cn string, usage x509.ExtKeyUsage, server bool, certName, keyName string) error {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		t := &x509.Certificate{
			SerialNumber: serial(),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now,
			NotAfter:     now.AddDate(20, 0, 0),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		}
		if server {
			t.DNSNames = []string{"localhost"}
			t.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
		}
		der, err := x509.CreateCertificate(rand.Reader, t, ca, &key.PublicKey, caKey)
		if err != nil {
			return err
		}
		if err := writePEM(filepath.Join(dir, certName), "CERTIFICATE", der, 0o644); err != nil {
			return err
		}
		kb, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return err
		}
		return writePEM(filepath.Join(dir, keyName), "EC PRIVATE KEY", kb, 0o600)
	}
	if err := issue("Knoll engine", x509.ExtKeyUsageServerAuth, true, tlsServerCert, tlsServerKey); err != nil {
		return err
	}
	if err := issue("Knoll", x509.ExtKeyUsageClientAuth, false, tlsClientCert, tlsClientKey); err != nil {
		return err
	}
	// The CA key is not kept: nothing else is ever signed.
	return writePEM(filepath.Join(dir, tlsCA), "CERTIFICATE", caDER, 0o644)
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

func writePEM(path, typ string, der []byte, mode os.FileMode) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), mode)
}
