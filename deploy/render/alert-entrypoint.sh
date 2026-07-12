#!/bin/sh

set -eu

secret_file=/etc/secrets/telegram-bot-token
runtime_file=/tmp/spotter-telegram-bot-token

if [ "${SPOTTER_ALERT_DRIVER:-stdout}" != "telegram" ]; then
  exec /usr/local/bin/alert-relay
fi

if [ "${TELEGRAM_BOT_TOKEN_FILE:-$runtime_file}" != "$runtime_file" ]; then
  printf '%s\n' 'spotter alert entrypoint: telegram_token_path_invalid' >&2
  exit 1
fi

if [ ! -f "$secret_file" ] || [ -L "$secret_file" ] || [ ! -r "$secret_file" ]; then
  printf '%s\n' 'spotter alert entrypoint: telegram_token_secret_unavailable' >&2
  exit 1
fi

umask 077
temporary_file="$(mktemp "${runtime_file}.XXXXXX")"
trap 'rm -f "$temporary_file"' EXIT HUP INT TERM
cp "$secret_file" "$temporary_file"
chmod 600 "$temporary_file"
mv -f "$temporary_file" "$runtime_file"
trap - EXIT HUP INT TERM

export TELEGRAM_BOT_TOKEN_FILE="$runtime_file"
exec /usr/local/bin/alert-relay
