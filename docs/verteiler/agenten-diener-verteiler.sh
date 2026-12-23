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
