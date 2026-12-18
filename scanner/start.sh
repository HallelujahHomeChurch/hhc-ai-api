#!/bin/sh
set -eu
# If the update mirror is unavailable the daemon still enforces maximum age.
freshclam --config-file=/etc/clamav/desk-update.conf --quiet || true
freshclam --config-file=/etc/clamav/desk-update.conf --daemon --foreground --quiet &
exec clamd --config-file=/etc/clamav/desk.conf --foreground
