// Package tlscerts erzeugt die TLS-Materialien des Agenten-Dieners:
// eine eigene CA (ca.crt/ca.key) plus ein Server-Zertifikat (server.crt/
// server.key, ECDSA P-256), signiert von genau dieser CA. Reine stdlib
// (crypto/x509, crypto/ecdsa), keine Abhaengigkeiten.
//
// Grundsaetze laut Addon-Plan (Task B):
//   - Idempotent: eine bestehende CA wird WIEDERVERWENDET, nur das
//     Server-Zertifikat wird erneuert. Eine halbe CA (nur crt oder nur
//     key) ist ein lauter Fehler — kein stilles Neuanlegen.
//   - Laute Meldung: jeder Aufrufer bekommt ein Log-Func, damit sichtbar
//     wird, was erzeugt bzw. wiederverwendet wurde.
//   - Der Client pinnt die CA-Datei (curl --cacert .../ca.crt); ein
//     System-Zertifikatsspeicher wird nicht gebraucht.
package tlscerts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Dateinamen im tls-Verzeichnis.
const (
	CAFileName        = "ca.crt"
	CAKeyFileName     = "ca.key"
	ServerFileName    = "server.crt"
	ServerKeyFileName = "server.key"
)

// certLifetimeDays ist die Laufzeit des Server-Zertifikats (Plan Task B:
// 825 Tage).
const certLifetimeDays = 825

// Result beschreibt, was Init getan (bzw. vorgefunden) hat.
type Result struct {
	Dir       string // das tls-Verzeichnis
	CAPath    string // ca.crt
	CAKeyPath string // ca.key
	CertPath  string // server.crt
	KeyPath   string // server.key
	CAReused  bool   // true: bestehende CA wiederverwendet, false: neu erzeugt
	NotAfter  time.Time
}

// Init erzeugt in dir die CA (falls noetig) und immer ein frisches
// Server-Zertifikat. logf bekommt die lauten Meldungen ("CA wiederver-
// wendet", "CA neu erzeugt", "Server-Zertifikat erneuert" …). SANs des
// Server-Zertifikats: Hostname, localhost und alle nicht-loopback
// IP-Adressen der Maschine.
func Init(dir string, logf func(format string, args ...any)) (*Result, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("tls-Verzeichnis %s nicht anlegbar: %w", dir, err)
	}

	ca, caKey, caReused, err := loadOrCreateCA(dir, logf)
	if err != nil {
		return nil, err
	}

	certPEM, keyPEM, notAfter, err := issueServerCert(ca, caKey, logf)
	if err != nil {
		return nil, err
	}

	paths := &Result{
		Dir:       dir,
		CAPath:    filepath.Join(dir, CAFileName),
		CAKeyPath: filepath.Join(dir, CAKeyFileName),
		CertPath:  filepath.Join(dir, ServerFileName),
		KeyPath:   filepath.Join(dir, ServerKeyFileName),
		CAReused:  caReused,
		NotAfter:  notAfter,
	}
	if err := os.WriteFile(paths.CertPath, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("%s schreiben: %w", paths.CertPath, err)
	}
	if err := os.WriteFile(paths.KeyPath, keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("%s schreiben: %w", paths.KeyPath, err)
	}
	logf("Server-Zertifikat erneuert: %s (gueltig bis %s, Signatur: %s)",
		paths.CertPath, notAfter.Format(time.RFC3339), paths.CAPath)
	return paths, nil
}

// loadOrCreateCA holt die CA aus dir: beide Dateien vorhanden ->
// wiederverwenden (Key muss zum Cert passen), keine Datei -> neu erzeugen,
// genau eine Datei -> lauter Fehler.
func loadOrCreateCA(dir string, logf func(string, ...any)) (*x509.Certificate, *ecdsa.PrivateKey, bool, error) {
	certPath := filepath.Join(dir, CAFileName)
	keyPath := filepath.Join(dir, CAKeyFileName)
	certData, certErr := os.ReadFile(certPath)
	keyData, keyErr := os.ReadFile(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		ca, key, err := parseCAPEM(certData, keyData)
		if err != nil {
			return nil, nil, false, fmt.Errorf("bestehende CA in %s unbrauchbar: %w", dir, err)
		}
		logf("CA wiederverwendet: %s (Aussteller bleibt derselbe, nur das Server-Zertifikat wird erneuert)", certPath)
		return ca, key, true, nil
	case certErr != nil && keyErr != nil:
		ca, key, err := createCA(dir, logf)
		if err != nil {
			return nil, nil, false, err
		}
		return ca, key, false, nil
	default:
		missing := CAFileName
		if certErr == nil {
			missing = CAKeyFileName
		}
		return nil, nil, false, fmt.Errorf("CA in %s ist unvollstaendig: %s fehlt (weder neu erzeugbar noch wiederverwendbar — bitte aufraeumen)", dir, missing)
	}
}

// parseCAPEM dekodiert CA-Cert+Key und prueft, dass der Key zum Cert
// gehoert — sonst waere es eine still gefaelschte CA.
func parseCAPEM(certData, keyData []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(certData)
	if block == nil {
		return nil, nil, fmt.Errorf("%s ist kein PEM", CAFileName)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%s ist kein gueltiges Zertifikat: %w", CAFileName, err)
	}
	if !ca.IsCA {
		return nil, nil, fmt.Errorf("%s: Zertifikat hat BasicConstraints IsCA=false", CAFileName)
	}
	keyBlock, _ := pem.Decode(keyData)
	if keyBlock == nil {
		return nil, nil, fmt.Errorf("%s ist kein PEM", CAKeyFileName)
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%s ist kein gueltiger ECDSA-Schluessel: %w", CAKeyFileName, err)
	}
	caPub, ok := ca.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, nil, fmt.Errorf("%s: Public-Key ist kein ECDSA-Schluessel (%T)", CAFileName, ca.PublicKey)
	}
	if !caPub.Equal(&key.PublicKey) {
		return nil, nil, fmt.Errorf("%s passt nicht zu %s (different public key)", CAKeyFileName, CAFileName)
	}
	return ca, key, nil
}

// createCA erzeugt die eigene CA (ECDSA P-256, 10 Jahre) und schreibt
// ca.crt (0644) + ca.key (0600).
func createCA(dir string, logf func(string, ...any)) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("CA-Schluessel: %w", err)
	}
	hostname, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber:          serialNumber(),
		Subject:               pkix.Name{CommonName: "Agenten-Diener CA (" + hostname + ")"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("CA-Zertifikat: %w", err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, fmt.Errorf("CA-Zertifikat (Round-Trip): %w", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM, err := marshalECKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("CA-Schluessel-PEM: %w", err)
	}
	caPath := filepath.Join(dir, CAFileName)
	keyPath := filepath.Join(dir, CAKeyFileName)
	if err := os.WriteFile(caPath, caPEM, 0o644); err != nil {
		return nil, nil, fmt.Errorf("%s schreiben: %w", caPath, err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, nil, fmt.Errorf("%s schreiben: %w", keyPath, err)
	}
	logf("CA neu erzeugt: %s (Schluessel %s, 0600)", caPath, keyPath)
	return ca, key, nil
}

// issueServerCert erzeugt das Server-Zertifikat (ECDSA P-256, 825 Tage,
// SAN: Hostname + localhost + alle nicht-loopback IPs), signiert von ca.
func issueServerCert(ca *x509.Certificate, caKey *ecdsa.PrivateKey, logf func(string, ...any)) (certPEM, keyPEM []byte, notAfter time.Time, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("Server-Schluessel: %w", err)
	}
	hostname, _ := os.Hostname()
	dnsNames := []string{hostname, "localhost"}
	ipAddrs, err := machineIPs()
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	notAfter = time.Now().AddDate(0, 0, certLifetimeDays)
	tmpl := &x509.Certificate{
		SerialNumber: serialNumber(),
		Subject:      pkix.Name{CommonName: hostname},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ipAddrs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("Server-Zertifikat: %w", err)
	}
	keyPEM, err = marshalECKey(key)
	if err != nil {
		return nil, nil, time.Time{}, fmt.Errorf("Server-Schluessel-PEM: %w", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	logf("SANs: %v + IPs %v", dnsNames, ipStrings(ipAddrs))
	return certPEM, keyPEM, notAfter, nil
}

// machineIPs liefert alle nicht-loopback IP-Adressen der Maschine
// (sortiert, deterministisch).
func machineIPs() ([]net.IP, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("Netzwerkschnittstellen: %w", err)
	}
	seen := map[string]bool{}
	out := make([]net.IP, 0)
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			s := ip.String()
			if seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, nil
}

// ipStrings macht die IPs fuer die laute Meldung lesbar.
func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

// serialNumber erzeugt eine positive Zufallsserialnummer (128 Bit).
func serialNumber() *big.Int {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, _ := rand.Int(rand.Reader, limit)
	return n
}

// marshalECKey serialisiert einen ECDSA-Schluessel als PEM ("EC PRIVATE
// KEY").
func marshalECKey(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// ParseServerCert liest ein Server-Zertifikat von Platte und liefert
// das geparste Zertifikat (fuer setup --check: Gueltigkeit anzeigen).
func ParseServerCert(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s ist kein PEM", path)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s ist kein gueltiges Zertifikat: %w", path, err)
	}
	return cert, nil
}
