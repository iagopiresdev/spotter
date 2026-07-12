#!/bin/sh

set -eu

if [ "${SPOTTER_RUNTIME_ARMED:-}" != 1 ]; then
  printf '%s\n' 'spotter service entrypoint: runtime_held'
  trap 'exit 0' INT TERM
  while :; do
    sleep 86400 &
    wait "$!" || true
  done
fi

if [ "$#" -eq 0 ]; then
  printf '%s\n' 'spotter service entrypoint: service_command_missing' >&2
  exit 64
fi

exec "$@"
