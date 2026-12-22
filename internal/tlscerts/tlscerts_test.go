package tlscerts

import (
	"crypto/ecdsa"
	"crypto/x509"

	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	res, err := Init(dir, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.CAReused {
		t.Error("erster Aufruf: CAReused muss false sein")
	}
	// Alle vier Dateien muessen existieren; ca.key/server.key 0600.
	for _, p := range []struct {
		path string
		mode os.FileMode
	}{
		{res.CAPath, 0o644},
		{res.CAKeyPath, 0o600},
		{res.CertPath, 0o644},
		{res.KeyPath, 0o600},
	} {
		fi, err := os.Stat(p.path)
		if err != nil {
			t.Errorf("%s: %v", p.path, err)
			continue
		}
		if fi.Mode().Perm() != p.mode {
			t.Errorf("%s: Modus = %v, erwartet %v", p.path, fi.Mode().Perm(), p.mode)
		}
	}

	// Round-Trip: Server-Zertifikat verifiziert gegen die CA.
	caPEM, err := os.ReadFile(res.CAPath)
	if err != nil {
		t.Fatalf("ca.crt: %v", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		t.Fatal("ca.crt liefert keine Zertifikate")
	}
	srvCert, err := ParseServerCert(res.CertPath)
	if err != nil {
		t.Fatalf("ParseServerCert: %v", err)
	}
	if _, err := srvCert.Verify(x509.VerifyOptions{
		Roots:       caPool,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSName:     "localhost",
		CurrentTime: time.Now(),
	}); err != nil {
		t.Errorf("Verify gegen CA: %v", err)
	}

	// SAN-Inhalt: Hostname + localhost.
	hostname, _ := os.Hostname()
	wantSANs := map[string]bool{hostname: false, "localhost": false}
	for _, dns := range srvCert.DNSNames {
		if _, ok := wantSANs[dns]; ok {
			wantSANs[dns] = true
		}
	}
	for name, seen := range wantSANs {
		if !seen {
			t.Errorf("SAN %q fehlt (vorhanden: %v)", name, srvCert.DNSNames)
		}
	}
	// Laufzeit etwa 825 Tage.
	days := int(srvCert.NotAfter.Sub(srvCert.NotBefore).Hours() / 24)
	if days < 824 || days > 826 {
		t.Errorf("Laufzeit = %d Tage, erwartet ~825", days)
	}
	if srvCert.NotAfter.Sub(res.NotAfter) > time.Second {
		t.Errorf("Result.NotAfter (%v) weicht vom Zertifikat ab (%v)", res.NotAfter, srvCert.NotAfter)
	}
	// ECDSA P-256.
	if _, ok := srvCert.PublicKey.(*ecdsa.PublicKey); !ok {
		t.Errorf("Server-Public-Key ist %T, erwartet *ecdsa.PublicKey", srvCert.PublicKey)
	}
	// IP-SANs: alle nicht-loopback Maschinen-IPs muessen drinnen sein.
	ifaces, _ := net.Interfaces()
	machineIPs := map[string]bool{}
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() {
				machineIPs[ipn.IP.String()] = true
			}
		}
	}
	certIPs := map[string]bool{}
	for _, ip := range srvCert.IPAddresses {
		certIPs[ip.String()] = true
	}
	for ip := range machineIPs {
		if !certIPs[ip] {
			t.Errorf("SAN-IP %q fehlt im Zertifikat", ip)
		}
	}
	for ip := range certIPs {
		if !machineIPs[ip] {
			t.Errorf("Zertifikat-IP %q ist weder Maschinen-IP noch loopback-Ausschluss ok", ip)
		}
	}
}

func TestInitReusesCA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	first, err := Init(dir, nil)
	if err != nil {
		t.Fatalf("Init 1: %v", err)
	}
	caBefore, err := os.ReadFile(first.CAPath)
	if err != nil {
		t.Fatal(err)
	}
	keyBefore, err := os.ReadFile(first.CAKeyPath)
	if err != nil {
		t.Fatal(err)
	}

	var logLines []string
	second, err := Init(dir, func(format string, args ...any) {
		logLines = append(logLines, format)
	})
	if err != nil {
		t.Fatalf("Init 2: %v", err)
	}
	if !second.CAReused {
		t.Error("zweiter Aufruf: CAReused muss true sein")
	}
	caAfter, _ := os.ReadFile(second.CAPath)
	keyAfter, _ := os.ReadFile(second.CAKeyPath)
	if string(caBefore) != string(caAfter) || string(keyBefore) != string(keyAfter) {
		t.Error("CA wurde beim zweiten Aufruf erneuert, obwohl sie wiederverwendet werden sollte")
	}
	joined := strings.Join(logLines, "\n")
	if !strings.Contains(joined, "wiederverwendet") {
		t.Errorf("laute Meldung nennt Wiederverwendung nicht:\n%s", joined)
	}
}

func TestInitHalfCAIsLoud(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Nur ca.crt, kein ca.key -> lauter Fehler, kein Neuanlegen.
	if err := os.WriteFile(filepath.Join(dir, CAFileName), []byte("müll"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Init(dir, nil)
	if err == nil || !strings.Contains(err.Error(), CAKeyFileName) {
		t.Errorf("halbe CA: %v, erwartet lauten Fehler mit ca.key", err)
	}
	// Umgekehrt.
	dir2 := filepath.Join(t.TempDir(), "tls")
	if err := os.MkdirAll(dir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, CAKeyFileName), []byte("müll"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Init(dir2, nil)
	if err == nil || !strings.Contains(err.Error(), CAFileName) {
		t.Errorf("halbe CA (key da): %v, erwartet lauten Fehler mit ca.crt", err)
	}
}

func TestInitBrokenCAPEM(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	res, err := Init(dir, nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	// ca.crt durch Muell ersetzen -> beim zweiten Mal laut.
	if err := os.WriteFile(res.CAPath, []byte("kein pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Init(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "wiederverwendet") && !strings.Contains(err.Error(), "PEM") {
		t.Errorf("kaputte CA: %v, erwartet lauten Fehler", err)
	}
}
