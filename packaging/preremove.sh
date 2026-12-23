#!/bin/sh
# Pre-remove: stop the service before the binary disappears.
set -e

if command -v systemctl >/dev/null 2>&1; then
  systemctl stop whereis.service 2>/dev/null || true
  systemctl disable whereis.service 2>/dev/null || true
fi

exit 0
