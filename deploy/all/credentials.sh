#!/usr/bin/env bash
# Only this job can write the master copy and the process-specific volumes.
set -euo pipefail
umask 077
cd /state
if [[ ! -d keys ]]; then
  work=$(mktemp -d)
  bash /opt/aster/prepare.sh "$work/keys"
  cat >> "$work/keys/discovery.env" <<ENV
ONES_WEBHOOK_SIGNING_KEY=$(openssl rand -base64 32)
MINIO_ROOT_USER=$(openssl rand -hex 10)
MINIO_ROOT_PASSWORD=$(openssl rand -hex 20)
ONES_FILESTORE_S3_ACCESS_KEY_ID=$(openssl rand -hex 10)
ONES_FILESTORE_S3_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
ENV
  # A failed first run must never expose a half-written master key set.
  pending=$(mktemp -d /state/pending.XXXXXXXX)
  cp -a "$work/keys/." "$pending"
  mv "$pending" keys
elif ! openssl verify -CAfile keys/ca.pem keys/identity.pem keys/resource.pem >/dev/null; then
  # prepare.sh discards its CA key. Renew the complete RPC trust set only
  # after expiry, leaving every application password and signing key intact.
  work=$(mktemp -d)
  bash /opt/aster/prepare.sh "$work/renew"
  for file in ca.pem resource.key identity.key resource.pem identity.pem; do
    cp "$work/renew/$file" keys/.next
    mv keys/.next "keys/$file"
  done
fi
source keys/discovery.env
# All values are generated locally using hex/base64 or fixed labels.
write_env() {
  local dest=$1 key
  shift
  for key; do printf '%s=%s\n' "$key" "${!key}"; done > "$dest/.next"
  mv "$dest/.next" "$dest/env"
}
write_database_env() {
  local ONES_DATABASE_URL="postgres://$2:$3@postgres:5432/ones?sslmode=disable"
  write_env "$1" ONES_DATABASE_URL
}
write_env /registry NACOS_AUTH_TOKEN NACOS_AUTH_IDENTITY_KEY NACOS_AUTH_IDENTITY_VALUE
write_env /storage MINIO_ROOT_USER MINIO_ROOT_PASSWORD
write_env /sdk ONES_DISCOVERY_NAMESPACE ONES_DISCOVERY_USERNAME ONES_DISCOVERY_PASSWORD ONES_DISCOVERY_GROUP ONES_DISCOVERY_CLUSTER
write_env /files ONES_FILESTORE_S3_ACCESS_KEY_ID ONES_FILESTORE_S3_SECRET_ACCESS_KEY
write_env /webhook ONES_WEBHOOK_SIGNING_KEY
printf '%s\n' "$ONES_POSTGRES_PASSWORD" > /postgres/password
write_database_env /seed ones "$ONES_POSTGRES_PASSWORD"
write_database_env /database aster_runtime "$ASTER_RUNTIME_PASSWORD"
# Upgrade retained state in place. Recreating a service volume must reuse the
# password used to create its LOGIN, even after an interrupted first startup.
for service in identity project workitem planning insights; do
  key="keys/$service.password"
  if [[ ! -f $key ]]; then
    openssl rand -hex 24 > keys/.next
    mv keys/.next "$key"
  fi
  write_database_env "/db/$service" "aster_${service}_runtime" "$(< "$key")"
done
for role in identity resource; do
  cp keys/ca.pem "/$role/ca.pem"
  cp "keys/$role.pem" "/$role/rpc.pem"
  cp "keys/$role.key" "/$role/rpc.key"
  chmod 0400 "/$role/"*
done
chown -R 10001:10001 /seed /database /db /sdk /files /webhook /identity /resource
