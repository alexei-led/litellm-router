#!/usr/bin/env bash
# Keep generated keys inside this checkout and out of Git.
set -euo pipefail

compose_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
umask 077

env_file="$compose_dir/.env"
key_file="$compose_dir/secrets/router-hmac"
tmp=""
trap 'if [[ -n "$tmp" ]]; then rm -f -- "$tmp"; fi' EXIT

env_pattern=$'^LITELLM_MASTER_KEY=sk-local-[0-9a-f]{48}\nPOSTGRES_PASSWORD=[0-9a-f]{48}$'
if [[ ! -f "$env_file" || ! $(<"$env_file") =~ $env_pattern ]]; then
  tmp=$(mktemp "$env_file.XXXXXXXX")
  master_key=$(openssl rand -hex 24)
  postgres_password=$(openssl rand -hex 24)
  printf 'LITELLM_MASTER_KEY=sk-local-%s\nPOSTGRES_PASSWORD=%s\n' \
    "$master_key" "$postgres_password" >"$tmp"
  [[ $(<"$tmp") =~ $env_pattern ]] || {
    printf 'Invalid local key output\n' >&2; exit 1
  }
  chmod 0600 "$tmp"
  mv -f -- "$tmp" "$env_file"
  tmp=""
fi

mkdir -p "$compose_dir/secrets"
key_pattern='^[0-9a-f]{64}$'
if [[ ! -f "$key_file" || ! $(<"$key_file") =~ $key_pattern ]]; then
  tmp=$(mktemp "$key_file.XXXXXXXX")
  openssl rand -hex 32 >"$tmp"
  [[ $(<"$tmp") =~ $key_pattern ]] || {
    printf 'Invalid HMAC key output\n' >&2; exit 1
  }
  # Compose bind mounts preserve file mode. Allow the non-root router to read
  # the file; the host directory is private (0700).
  chmod 0444 "$tmp"
  mv -f -- "$tmp" "$key_file"
  tmp=""
fi

if [[ ${1:-} == --redis-tls ]]; then
  tls_dir="$compose_dir/secrets/redis-tls"
  if [[ ! -f "$tls_dir/server.key" ]] ||
    ! openssl x509 -checkend 0 -noout -in "$tls_dir/ca.pem" >/dev/null 2>&1; then
    tmp_dir=$(mktemp -d "$compose_dir/secrets/redis-tls.XXXXXXXX")
    trap 'if [[ -n "$tmp_dir" ]]; then rm -rf -- "$tmp_dir"; fi' EXIT
    openssl req -x509 -newkey rsa:2048 -nodes -days 30 \
      -subj /CN=redis -addext subjectAltName=DNS:redis \
      -keyout "$tmp_dir/server.key" -out "$tmp_dir/ca.pem" >/dev/null 2>&1
    # The directory is host-private. Container users need these bind mounts.
    chmod 0444 "$tmp_dir/server.key" "$tmp_dir/ca.pem"
    openssl x509 -checkend 0 -noout -in "$tmp_dir/ca.pem" >/dev/null
    if [[ -d "$tls_dir" ]]; then
      # Publish the CA last so an interrupted replacement is retried.
      rm -f -- "$tls_dir/ca.pem"
      mv -f -- "$tmp_dir/server.key" "$tls_dir/server.key"
      mv -- "$tmp_dir/ca.pem" "$tls_dir/ca.pem"
      rmdir -- "$tmp_dir"
    else
      mv -- "$tmp_dir" "$tls_dir"
    fi
    tmp_dir=""
  fi
fi
