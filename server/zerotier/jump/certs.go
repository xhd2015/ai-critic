package jump

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

type CertificateStatus struct {
	RootPresent bool   `json:"rootPresent"`
	LeafPresent bool   `json:"leafPresent"`
	RootExpires string `json:"rootExpires,omitempty"`
	LeafExpires string `json:"leafExpires,omitempty"`
}

type certBundle struct {
	CAPEM       []byte
	RootExpires time.Time
	LeafExpires time.Time
	TLSConfig   *tls.Config
}

func certDir(dataDir string) string { return filepath.Join(dataDir, "certs") }

func rootPaths(dataDir string) (certPath, keyPath string) {
	return filepath.Join(certDir(dataDir), "zt-ca.crt"), filepath.Join(certDir(dataDir), "zt-ca.key")
}

func leafPaths(dataDir string) (certPath, keyPath string) {
	return filepath.Join(certDir(dataDir), "dot-server.crt"), filepath.Join(certDir(dataDir), "dot-server.key")
}

func loadCertPool(caFile string) (*x509.CertPool, error) {
	data, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("invalid CA certificate in %s", caFile)
	}
	return pool, nil
}

func serializeSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

func writeFile0600(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func parseCA(dataDir string) (*x509.Certificate, []byte, error) {
	caPath, _ := rootPaths(dataDir)
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, nil, err
	}
	caBlock, _ := pem.Decode(caPEM)
	if caBlock == nil {
		return nil, nil, fmt.Errorf("invalid CA PEM")
	}
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	return caCert, caPEM, nil
}

func parseLeaf(dataDir string) (*x509.Certificate, error) {
	leafPath, _ := leafPaths(dataDir)
	leafPEM, err := os.ReadFile(leafPath)
	if err != nil {
		return nil, err
	}
	leafBlock, _ := pem.Decode(leafPEM)
	if leafBlock == nil {
		return nil, fmt.Errorf("invalid DoT leaf PEM")
	}
	return x509.ParseCertificate(leafBlock.Bytes)
}

func certificateStatus(dataDir string) CertificateStatus {
	st := CertificateStatus{}
	if ca, _, err := parseCA(dataDir); err == nil {
		st.RootPresent = true
		st.RootExpires = ca.NotAfter.UTC().Format(time.RFC3339)
	}
	if leaf, err := parseLeaf(dataDir); err == nil {
		st.LeafPresent = true
		st.LeafExpires = leaf.NotAfter.UTC().Format(time.RFC3339)
	}
	return st
}

func ensureCertificates(dataDir, serverName string) (*certBundle, error) {
	now := time.Now()
	caCert, caPEM, caErr := parseCA(dataDir)
	needCA := caErr != nil || !caCert.IsCA || now.After(caCert.NotAfter.Add(-24*time.Hour))
	leafCert, leafErr := parseLeaf(dataDir)
	needLeaf := needCA || leafErr != nil || now.After(leafCert.NotAfter.Add(-30*24*time.Hour)) || !leafMatches(leafCert, serverName)

	if needCA || needLeaf {
		if err := os.MkdirAll(certDir(dataDir), 0700); err != nil {
			return nil, err
		}
	}
	if needCA {
		var err error
		caCert, caPEM, err = generateCA(dataDir, now)
		if err != nil {
			return nil, err
		}
		needLeaf = true
	}
	if needLeaf {
		var err error
		leafCert, err = generateLeaf(dataDir, caCert, serverName, now)
		if err != nil {
			return nil, err
		}
	}

	leafCertPath, leafKeyPath := leafPaths(dataDir)
	cert, err := tls.LoadX509KeyPair(leafCertPath, leafKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load DoT keypair: %w", err)
	}
	return &certBundle{
		CAPEM:       caPEM,
		RootExpires: caCert.NotAfter,
		LeafExpires: leafCert.NotAfter,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
	}, nil
}

func leafMatches(cert *x509.Certificate, serverName string) bool {
	for _, name := range cert.DNSNames {
		if name == serverName {
			return true
		}
	}
	return false
}

func generateCA(dataDir string, now time.Time) (*x509.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := serializeSerial()
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ZT Jump CA (ai-critic)", Organization: []string{"ai-critic"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certPath, keyPath := rootPaths(dataDir)
	if err := writeFile0600(certPath, certPEM); err != nil {
		return nil, nil, err
	}
	if err := writeFile0600(keyPath, keyPEM); err != nil {
		return nil, nil, err
	}
	return cert, certPEM, nil
}

func generateLeaf(dataDir string, ca *x509.Certificate, serverName string, now time.Time) (*x509.Certificate, error) {
	caPath, caKeyPath := rootPaths(dataDir)
	caCertPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	caKeyPEM, err := os.ReadFile(caKeyPath)
	if err != nil {
		return nil, err
	}
	caBlock, _ := pem.Decode(caCertPEM)
	keyBlock, _ := pem.Decode(caKeyPEM)
	if caBlock == nil || keyBlock == nil {
		return nil, fmt.Errorf("invalid CA material")
	}
	parsedCA, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		return nil, err
	}
	caKeyAny, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, err
	}
	caKey, ok := caKeyAny.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("CA key is not ECDSA")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := serializeSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: serverName, Organization: []string{"ai-critic"}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(1, 0, 0),
		DNSNames:     []string{serverName},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP("127.0.0.1"); ip != nil {
		// Loopback SAN helps local diagnostics without widening the LAN SAN.
		tmpl.IPAddresses = []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parsedCA, &key.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	leafCert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	certPath, keyPath := leafPaths(dataDir)
	if err := writeFile0600(certPath, certPEM); err != nil {
		return nil, err
	}
	if err := writeFile0600(keyPath, keyPEM); err != nil {
		return nil, err
	}
	return leafCert, nil
}
