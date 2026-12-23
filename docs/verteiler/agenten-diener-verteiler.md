# Agenten-Diener: Verteilungs- & TLS-Setup-Anleitung

Diese Anleitung fasst die automatisierte Einrichtung von **Agenten-Diener**
inklusive TLS-Transportverschlüsselung (Linux), zentralem Flotten-Token und
der Einbindung in **Hermes** (`diener-mcp`) zusammen.

---

## 1. Voraussetzungen

* Auf den Linux-Zielrechnern liegt das kompilierte Binary `agenten-diener`
  bereits vor (z. B. unter `~/agenten-diener` oder `/usr/local/bin/agenten-diener`).
* Vom Hermes-Host aus besteht ein passwortloser SSH-Zugang (per SSH-Key) zu den
  Linux-Zielrechnern.
* **Windows-Hinweis:** Windows-Diener können TLS seit dem 23.12.
  genauso wie ihre Linux-Kollegen — der Installer gibt es in zwei
  Varianten (`agenten-diener-setup-<build>.exe`
  = HTTP, `agenten-diener-setup-tls-<build>.exe` = TLS). Dieses Skript
  bindet Windows-Hosts als HTTP ein; eine Maschine lässt sich jederzeit auf
  HTTPS nachziehen (siehe Punkt 3, Schritt 4).
* **Agent-Registrierung:** `setup --install` legt auf Linux noch NICHT den
  Agenten in der Datenbank an (das erledigt nur der Windows-Installer). Das
  Verteilungs-Skript übernimmt den Schritt über
  `admin add-agent --token-file` mit — deshalb muss der gemeinsame Token auf
  der Zielmaschine liegen, BEVOR der Agent registriert wird.

---

## 2. Verteilungs-Skript (`deploy-diener-fleet.sh`)

Speichere das folgende Skript auf deinem **Hermes-Rechner**, passe die
Variablen `LINUX_HOSTS` (und optional `WINDOWS_HOSTS`) sowie `REMOTE_BIN` an
und führe es aus.

Was es pro Linux-Maschine tut: gemeinsamen Token ablegen → `setup --install`
→ Agent registrieren → TLS aktivieren (`setup --tls-init`) → Dienst neu
starten → die öffentliche `ca.crt` einsammeln. Am Ende steht die fertige
`fleet.json` mit einem einzigen `ca_cert`-Pin über alle gesammelten CAs.

```bash
#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# KONFIGURATION – Bitte an dein LAN anpassen
# ==============================================================================
AGENT_NAME="hermes"

# Linux-Zielrechner (Format: "kurzname=user@ip-oder-hostname")
LINUX_HOSTS=(
  "rechner-a=user@192.168.1.10"
  "rechner-b=user@192.168.1.11"
)

# Optional: Windows-Zielrechner (HTTP; TLS per setup --tls-init nachholbar)
# Format: "kurzname=ip-oder-hostname" (Token muss dort manuell abgelegt werden)
WINDOWS_HOSTS=(
  # "win-pc=192.168.1.20"
)

# Pfad zum Binary auf den Zielrechnern (relativ = im SSH-Home;
# oder absolut, z. B. /usr/local/bin/agenten-diener)
REMOTE_BIN="./agenten-diener"

# Lokale Pfade auf dem Hermes-Host
LOCAL_TOKEN_DIR="$HOME/.agenten-diener-token"
LOCAL_CA_DIR="$HOME/.agenten-diener-ca"
LOCAL_FLEET_JSON="$HOME/fleet.json"
FLEET_CA_PEM="$LOCAL_CA_DIR/fleet-ca.pem"

# ==============================================================================
# 1. Lokale Verzeichnisse & gemeinsamen Flotten-Token vorbereiten
# ==============================================================================
mkdir -p "$LOCAL_TOKEN_DIR" "$LOCAL_CA_DIR"
chmod 700 "$LOCAL_TOKEN_DIR"

TOKEN_FILE="$LOCAL_TOKEN_DIR/$AGENT_NAME"
if [[ ! -f "$TOKEN_FILE" ]]; then
  echo "-> Erzeuge neuen gemeinsamen Flotten-Token unter $TOKEN_FILE ..."
  openssl rand -hex 32 > "$TOKEN_FILE"
  chmod 600 "$TOKEN_FILE"
else
  echo "-> Nutze vorhandenen Flotten-Token unter $TOKEN_FILE"
fi

# Alte gesammelte CA-Bundle-Datei zurücksetzen
: > "$FLEET_CA_PEM"
HOSTS_JSON_ENTRIES=()

# ==============================================================================
# 2. Linux-Rechner einrichten, Token verteilen, Agent registrieren,
#    TLS aktivieren & CA einsammeln
# ==============================================================================
for entry in "${LINUX_HOSTS[@]}"; do
  NAME="${entry%%=*}"
  TARGET="${entry#*=}"
  HOST_ADDR="${TARGET#*@}"

  echo "========================================================"
  echo "Bearbeite Linux-Host: $NAME ($TARGET)"
  echo "========================================================"

  # Token-Verzeichnis auf Zielrechner anlegen und gemeinsamen Token kopieren
  ssh "$TARGET" "mkdir -p ~/.agenten-diener-token && chmod 700 ~/.agenten-diener-token"
  scp -q "$TOKEN_FILE" "$TARGET:~/.agenten-diener-token/$AGENT_NAME"
  ssh "$TARGET" "chmod 600 ~/.agenten-diener-token/$AGENT_NAME"

  # Installation, Agent-Registrierung, TLS aktivieren, Dienst neu starten.
  # add-agent ist idempotent (gleicher Agent + gleicher Token = Exit 0);
  # existiert der Agent schon MIT anderem Token, meldet er es laut und
  # rotate-token gleicht ihn in einem Schritt an.
  ssh "$TARGET" "
    $REMOTE_BIN setup --install
    $REMOTE_BIN admin add-agent --agent-id $AGENT_NAME --type $AGENT_NAME --host $NAME \
        --token-file ~/.agenten-diener-token/$AGENT_NAME \
      || $REMOTE_BIN admin rotate-token --agent-id $AGENT_NAME \
            --token-file ~/.agenten-diener-token/$AGENT_NAME
    $REMOTE_BIN setup --tls-init
    systemctl --user restart agenten-diener.service
  "

  # Öffentliches ca.crt einsammeln und an fleet-ca.pem anhängen
  SINGLE_CA="$LOCAL_CA_DIR/${NAME}.crt"
  scp -q "$TARGET:~/.agenten-diener/tls/ca.crt" "$SINGLE_CA"
  cat "$SINGLE_CA" >> "$FLEET_CA_PEM"
  echo "" >> "$FLEET_CA_PEM"

  HOSTS_JSON_ENTRIES+=("    \"$NAME\": \"https://${HOST_ADDR}:8471\"")
  echo "-> $NAME erfolgreich per HTTPS eingebunden."
done

# ==============================================================================
# 3. Optional: Windows-Rechner in die fleet.json aufnehmen (HTTP)
# ==============================================================================
for entry in ${WINDOWS_HOSTS[@]+"${WINDOWS_HOSTS[@]}"}; do
  NAME="${entry%%=*}"
  HOST_ADDR="${entry#*=}"
  HOSTS_JSON_ENTRIES+=("    \"$NAME\": \"http://${HOST_ADDR}:8471\"")
  echo "-> Windows-Host $NAME (HTTP) zur fleet.json hinzugefügt."
  echo "   WICHTIG: Kopiere $TOKEN_FILE auf $NAME nach"
  echo "   %USERPROFILE%\\.agenten-diener-token\\$AGENT_NAME"
done

# ==============================================================================
# 4. Fertige fleet.json schreiben
# ==============================================================================
# Einträge mit ",\n" trennen (lesbares JSON), abschließendes Komma abschneiden.
JOINED_HOSTS="$(printf '%s,\n' ${HOSTS_JSON_ENTRIES[@]+"${HOSTS_JSON_ENTRIES[@]}"})"
JOINED_HOSTS="${JOINED_HOSTS%,}"

# ca_cert nur setzen, wenn auch tatsächlich CAs eingesammelt wurden —
# ein leerer Pin wäre ein lauter Client-Fehler statt eines stillen Defaults.
CA_CERT_JSON=""
if [[ -s "$FLEET_CA_PEM" ]]; then
  CA_CERT_JSON="  \"ca_cert\": \"$FLEET_CA_PEM\""
fi

cat > "$LOCAL_FLEET_JSON" <<EOF
{
  "hosts": {
$JOINED_HOSTS
  },
  "agent": "$AGENT_NAME",
  "token_dir": "$LOCAL_TOKEN_DIR"$([ -n "$CA_CERT_JSON" ] && printf ',\n%s' "$CA_CERT_JSON")
}
EOF

echo "========================================================"
echo "Fertig! Konfiguration gespeichert unter: $LOCAL_FLEET_JSON"
echo "Gesammelte CA-Zertifikate unter:        $FLEET_CA_PEM"
echo "Testlauf starten mit:"
echo "  diener-cli --config $LOCAL_FLEET_JSON fleet"
echo "========================================================"
```

---

## 3. Skript ausführen & Flotte prüfen

1. **Ausführbar machen und starten:**
   ```bash
   chmod +x deploy-diener-fleet.sh
   ./deploy-diener-fleet.sh
   ```

2. **Gesundheit & TLS-Status aller Hosts testen:**
   ```bash
   diener-cli --config ~/fleet.json fleet
   ```
   Jeder Host muss `ok` melden; die `/health`-Antwort der Linux-Hosts
   enthält zusätzlich `"tls": true`.

3. **Falls ein Rechner vorher schon mit einem anderen Token installiert war
   und manuell registriert wurde (401-Fehler):** das Skript heilt das über
   den `rotate-token`-Zweig schon selbst; für die manuelle Nachrechnung auf
   dem betroffenen Zielrechner:
   ```bash
   agenten-diener admin rotate-token --agent-id hermes --token-file ~/.agenten-diener-token/hermes
   ```

4. **Windows-Host auf HTTPS nachziehen (optional):** auf dem Rechner
   `%USERPROFILE%\.agenten-diener\agenten-diener.exe setup --tls-init`
   ausführen (erzeugt Materialien + tls-Feld), Dienst neu starten
   (`nssm stop agenten-diener` + `nssm start agenten-diener`), die
   `ca.crt` aus `%USERPROFILE%\.agenten-diener\tls\` in das
   `ca_cert`-Bundle holen (Mehrzahl-Zertifikate in einer PEM sind erlaubt)
   und die URL in `fleet.json` von `http://` auf `https://` stellen.

---

## 4. Einbindung in Hermes (`diener-mcp`)

Trage den MCP-Server in die MCP-Konfiguration deines Hermes-Agenten ein:

```json
{
  "mcpServers": {
    "agenten-diener": {
      "command": "/pfad/zu/diener-mcp",
      "args": [
        "--config",
        "/home/DEIN_USER/fleet.json",
        "--agent",
        "hermes"
      ]
    }
  }
}
```

### Empfohlene Arbeitsanweisung für Hermes (`SKILL.md` / System-Prompt)

```text
Führe Aufgaben auf fernen LAN-Rechnern ausschließlich über die Werkzeuge des
MCP-Servers `agenten-diener` aus (nicht per direktem SSH).
- Prüfe verfügbare Rechner und deren Zustand mit `fleet` sowie unterstützte
  Fähigkeiten mit `caps`.
- Kurze Befehle kannst du direkt mit `submit` und `wait: true` ausführen.
- Länger laufende Jobs reichst du über `submit` ohne Warten ein, merkst dir
  die zurückgegebene `job_id` und fragst den Fortschritt oder das Endergebnis
  später gezielt über `status`, `jobs` oder `wait` ab.
- Übergib Befehle als sauberes `argv`-Array ohne Shell-Konstrukte.
```
