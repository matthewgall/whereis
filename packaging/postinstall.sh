#!/bin/sh
# Post-install: create the dedicated user and data directory if missing.
set -e

if ! id whereis >/dev/null 2>&1; then
  useradd --system --home-dir /var/lib/whereis --shell /usr/sbin/nologin whereis 2>/dev/null \
    || adduser -D -s /sbin/nologin -h /var/lib/whereis whereis 2>/dev/null \
    || true
fi

mkdir -p /var/lib/whereis
chown whereis:whereis /var/lib/whereis 2>/dev/null || chown nobody /var/lib/whereis 2>/dev/null || true
chmod 0750 /var/lib/whereis || true

if command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload || true
fi

exit 0
