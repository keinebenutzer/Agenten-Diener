// TLS-Teil des setup-Unterbefehls (Addon-Plan, Tasks B+C): die Frage
// "TLS aktivieren?" in der Installation, das Erzeugen der Materialien
// (tlscerts) samt tls-Feld in der Config und der Pruefpunkt tls in
// setup --check. Die Frage ist ueber einen injectierbaren
// io.Reader/io.Writer testbar, die TTY-Erkennung ueber ein abstrahier-
// bares Pruef-Func.
package setup

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agenten-diener/internal/config"
	"agenten-diener/internal/tlscerts"
)

// TLSDir ist das Zielverzeichnis der TLS-Materialien.
func TLSDir(home string) string {
	return filepath.Join(home, ".agenten-diener", "tls")
}

// defaultTTY ist die echte TTY-Erkennung: stdin muss ein Zeichen-
// GERAET sein UND dieselbe device-Nummer wie /dev/tty haben. Reine
// ModeCharDevice-Pruefung reicht nicht: /dev/null ist ebenfalls ein
// Zeichen-Geraet und wurde sonst fuer ein Terminal gehalten.
func defaultTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	ttyFi, err := os.Stat("/dev/tty")
	if err != nil {
		return false // kein Kontroll-Terminal (z.B. Container ohne)
	}
	std, ok1 := fi.Sys().(*syscall.Stat_t)
	tty, ok2 := ttyFi.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false
	}
	return std.Rdev == tty.Rdev
}

// AskTLS stellt die Install-Frage. Interaktiv (TTY, nicht --yes):
// "TLS aktivieren? (J/N) [N]" — J/Ja/Y/Yes (gross/klein) ist Ja, alles
// andere (inkl. Enter und EOF) ist der Default N. Nicht-interaktiv oder
// --yes: immer N, mit der Zeile "install: TLS nicht aktiviert (Default)".
func AskTLS(in io.Reader, out io.Writer, yes bool, isTTY func() bool) bool {
	if isTTY == nil {
		isTTY = defaultTTY
	}
	if yes || !isTTY() {
		fmt.Fprintln(out, "install: TLS nicht aktiviert (Default)")
		return false
	}
	fmt.Fprint(out, "TLS aktivieren? (J/N) [N] ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "j", "ja", "y", "yes":
		return true
	default:
		return false
	}
}

// InitTLS erzeugt (oder erneuert) die TLS-Materialien in
// <home>/.agenten-diener/tls und schreibt das tls-Feld in die Config
// (cfgPath). Idempotent: die CA wird wiederverwendet, das
// Server-Zertifikat erneuert. Rueckgabe: die tlscerts-Daten fuer den
// Aufrufer (Pfade + Gueltigkeit).
func InitTLS(cfg *config.Config, cfgPath string, out io.Writer) (*tlscerts.Result, error) {
	if out == nil {
		out = os.Stdout
	}
	dir := TLSDir(cfg.Home)
	logf := func(format string, args ...any) {
		fmt.Fprintf(out, "tls-init: "+format+"\n", args...)
	}
	res, err := tlscerts.Init(dir, logf)
	if err != nil {
		return nil, err
	}
	// tls-Feld in die Config schreiben (Skelett wird bei Bedarf angelegt).
	if err := SetTLSField(cfgPath, res.CertPath, res.KeyPath); err != nil {
		return nil, err
	}
	logf("tls-Feld in Config geschrieben: %s (cert: %s, key: %s)", cfgPath, res.CertPath, res.KeyPath)
	logf("Client-Pin: curl --cacert %s https://<maschine>:<port>/health", res.CAPath)
	return res, nil
}

// SetTLSField setzt das tls-Feld {cert, key} in der JSON-Config unter
// cfgPath — ohne alles andere anzuruehren. Fehlt die Datei, wird zuerst
// das Config-Skelett geschrieben. Ein tls-Feld, das kein JSON-Objekt ist,
// ist ein lauter Fehler.
func SetTLSField(cfgPath, certPath, keyPath string) error {
	if _, err := os.Stat(cfgPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("config %s nicht pruefbar: %w", cfgPath, err)
		}
		if _, err := WriteConfigSkeleton(cfgPath); err != nil {
			return fmt.Errorf("config-Skelett fuer tls-Feld: %w", err)
		}
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("config %s nicht lesbar: %w", cfgPath, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("config %s ist kein JSON-Objekt (tls-Feld nicht einblendbar): %w", cfgPath, err)
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	tlsJSON, err := json.Marshal(map[string]string{"cert": certPath, "key": keyPath})
	if err != nil {
		return fmt.Errorf("tls-Feld nicht serialisierbar: %w", err)
	}
	fields["tls"] = tlsJSON
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("config %s nicht serialisierbar: %w", cfgPath, err)
	}
	out = append(out, '\n')
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		return fmt.Errorf("config %s nicht schreibbar: %w", cfgPath, err)
	}
	return nil
}

// CheckTLS ist der setup-Pruefpunkt tls: deaktiviert (kein tls-Feld),
// aktiv (Cert parsebar, gueltig bis …) oder fehlt (tls gesetzt, aber
// Cert unlesbar/kaputt/abgelaufen) — mit Behebungsbefehl.
func CheckTLS(cfg *config.Config) Check {
	if cfg.TLS == nil {
		return Check{Name: "tls", Status: "ok", Detail: "deaktiviert (HTTP)"}
	}
	cert, err := tlscerts.ParseServerCert(cfg.TLS.Cert)
	if err != nil {
		return Check{Name: "tls", Status: "fehlt",
			Detail: fmt.Sprintf("tls ist gesetzt, aber das Cert %s fehlt oder ist unlesbar: %v", cfg.TLS.Cert, err),
			FixCmd: "diener setup --tls-init"}
	}
	if time.Now().After(cert.NotAfter) {
		return Check{Name: "tls", Status: "fehlt",
			Detail: fmt.Sprintf("tls ist gesetzt, aber das Cert %s ist abgelaufen (%s)", cfg.TLS.Cert, cert.NotAfter.Format("2006-01-02")),
			FixCmd: "diener setup --tls-init"}
	}
	return Check{Name: "tls", Status: "ok",
		Detail: fmt.Sprintf("aktiv (Cert gueltig bis %s)", cert.NotAfter.Format("2006-01-02"))}
}
