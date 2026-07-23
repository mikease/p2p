#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
SECRET_DIR="$SCRIPT_DIR/secrets"
umask 077
mkdir -p "$SECRET_DIR"
chmod 700 "$SECRET_DIR"

generate_secret() {
  path="$SECRET_DIR/$1"
  if [ -s "$path" ]; then
    chmod 444 "$path"
    echo "保留已有密钥: $path"
    return
  fi
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 32 > "$path"
  else
    od -An -N32 -tx1 /dev/urandom | tr -d ' \n' > "$path"
    printf '\n' >> "$path"
  fi
  # Docker Compose implements file-backed secrets as bind mounts. Keeping the
  # directory at 0700 protects them on the host; 0444 lets the non-root
  # container process read the individual read-only mount.
  chmod 444 "$path"
  echo "已生成密钥: $path"
}

generate_secret deployment_token
generate_secret ticket_secret
generate_secret internal_token
generate_secret admin_token

echo "密钥已就绪。不要提交或发送 secrets 目录。"
