#!/usr/bin/env bash
# build_windows.sh — baut das Windows-Paar:
#   dist/agenten-diener-<version>.exe            (Diener)
#   dist/agenten-diener-setup-<version>.exe      (klickbarer Installer mit Embed)
# Ablauf: Querbau -> Embed ueberschreiben -> rsrc-Manifest (.syso) ->
# Installer-Bau mit ldflags -> SHA256 beider Artefakte ausgeben.
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local CGO_ENABLED=0
VERSION="${VERSION:-$(git describe --tags --always --dirty)}"
mkdir -p dist

# 1) Diener-Binary (Querbau).
GOOS=windows GOARCH=amd64 go build -trimpath -o "dist/agenten-diener-${VERSION}.exe" ./cmd/diener

# 2) Embed im Installer aktualisieren (Platzhalter im Repo, echtes
#    Binary nur im Build — die SHA-Pruefung im Installer haelt beide
#    fest zusammen).
cp "dist/agenten-diener-${VERSION}.exe" cmd/diener-setup/embed/agenten-diener.exe

# 3) Manifest-Ressource (.syso) — laeuft auf dem HOST (nicht gequert),
#    Generierung braucht Netzwerk einmalig.
if [ ! -f cmd/diener-setup/rsrc_windows_amd64.syso ] || [ cmd/diener-setup/manifest.xml -nt cmd/diener-setup/rsrc_windows_amd64.syso ]; then
  GOOS=linux GOARCH=amd64 go run github.com/akavel/rsrc@v0.10.2 -manifest cmd/diener-setup/manifest.xml -o cmd/diener-setup/rsrc_windows_amd64.syso
fi

# 4) Installer mit Versions- und SHA-ldflags.
SHA=$(sha256sum cmd/diener-setup/embed/agenten-diener.exe | cut -d' ' -f1)
GOOS=windows GOARCH=amd64 go build -trimpath \
  -ldflags "-X main.embeddedVersion=${VERSION} -X main.embeddedSHA=${SHA}" \
  -o "dist/agenten-diener-setup-${VERSION}.exe" ./cmd/diener-setup

# 4b) TLS-Variante (Nutzerentscheid 23.12.: eigene exe mit TLS im Namen).
# Dieselbe Codebasis, ein zusaetzliches ldflags-Feld: der Installer
# aktiviert nach der Installation setup --tls-init ueber den Diener.
GOOS=windows GOARCH=amd64 go build -trimpath \
  -ldflags "-X main.embeddedVersion=${VERSION} -X main.embeddedSHA=${SHA} -X main.tlsVariant=1" \
  -o "dist/agenten-diener-setup-tls-${VERSION}.exe" ./cmd/diener-setup

# 5) Belege.
sha256sum "dist/agenten-diener-${VERSION}.exe" \
          "dist/agenten-diener-setup-${VERSION}.exe" \
          "dist/agenten-diener-setup-tls-${VERSION}.exe"
ls -la dist/

# 6) Platzhalter zuruecksetzen: das echte Embed bleibt nur im gebauten
#    Installer — das Repo fuehrt nie ein Mehr-Megabyte-Binary.
printf 'PLATZHALTER—wird vom Build-Script durch das echte Diener-Binary ersetzt' > cmd/diener-setup/embed/agenten-diener.exe
