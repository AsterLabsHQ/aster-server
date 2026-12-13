#!/usr/bin/env bash
# Create disposable local credentials without touching the default .env.
set -euo pipefail
umask 077
dir=${1:-.ones-discovery-local}
mkdir "$dir" # refuse to overwrite any existing environment
cd "$dir"
cat > discovery.env <<ENV
ONES_POSTGRES_PASSWORD=$(openssl rand -hex 24)
ASTER_RUNTIME_PASSWORD=$(openssl rand -hex 24)
NACOS_AUTH_TOKEN=$(openssl rand -base64 48)
NACOS_AUTH_IDENTITY_KEY=aster-$(openssl rand -hex 8)
NACOS_AUTH_IDENTITY_VALUE=$(openssl rand -hex 24)
ASTER_REGISTRY_ADMIN_PASSWORD=$(openssl rand -hex 24)
ONES_DISCOVERY_USERNAME=aster
ONES_DISCOVERY_PASSWORD=$(openssl rand -hex 24)
ONES_DISCOVERY_NAMESPACE=aster-local
ONES_DISCOVERY_GROUP=ASTER
ONES_DISCOVERY_CLUSTER=DEFAULT
ENV
openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
  -subj /CN=aster-local-rpc -keyout ca.key -out ca.pem
for role in identity resource; do
  openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=aster.$role" -keyout "$role.key" -out "$role.csr"
  if [[ $role == identity ]]; then
    printf 'subjectAltName=DNS:aster.identity\nextendedKeyUsage=serverAuth\n' > extensions
  else
    echo extendedKeyUsage=clientAuth > extensions
  fi
  openssl x509 -req -in "$role.csr" -CA ca.pem -CAkey ca.key -CAcreateserial \
    -days 14 -extfile extensions -out "$role.pem"
done
rm ca.key ca.srl ./*.csr extensions
# Single-file read-only mounts for uid 10001, inside this 0700 directory.
chmod 0444 ./*.pem ./*.key
