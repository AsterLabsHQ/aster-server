#!/usr/bin/env bash
# Runs after migrations, before the application processes. Never echo secrets.
set -euo pipefail
umask 077
source /state/keys/discovery.env
export PGHOST=postgres PGDATABASE=ones PGUSER=ones PGPASSWORD=$ONES_POSTGRES_PASSWORD
sql() { psql -X -v ON_ERROR_STOP=1 "$@"; }
provision_runtime() {
  local role=$1 password=$2
  # Only fixed role names and locally generated hex passwords reach this job.
  [[ $role =~ ^[a-z0-9_]+$ && $password =~ ^[0-9a-f]+$ ]]
  if [[ $(sql -Atc "SELECT count(*) FROM pg_roles WHERE rolname='$role'") == 0 ]]; then
    printf "CREATE ROLE %s LOGIN NOINHERIT PASSWORD '%s';\n" "$role" "$password" | sql
  fi
  sql -v app_schema="$ONES_MIGRATION_SCHEMA" -v runtime_role="$role" -f provision-runtime.sql
}
provision_runtime aster_runtime "$ASTER_RUNTIME_PASSWORD"
for service in identity project workitem planning insights relay; do
  provision_runtime "aster_${service}_runtime" "$(< "/state/keys/$service.password")"
done
# Recover the initial setup link if create-tenant committed before its file
# was written. Existing owner links and established passwords are untouched.
sql -AtF ' ' -c "SELECT t.id,m.id FROM tenants t JOIN managed_logins l ON l.tenant_id=t.id
 JOIN tenant_members m ON m.tenant_id=t.id AND m.user_id=l.user_id
 WHERE t.slug='local' AND l.login='local-admin'" > /seed/principal
chown 10001:10001 /seed/principal
echo "Database provisioned"

base=http://nacos:8848/nacos/v1
post() {
  printf '%s' "$2" | curl -fsS --max-time 10 --data-binary @- "$base/$1"
}
login() {
  post auth/login "username=$1&password=$2" | jq -er .accessToken
}
if ! token=$(login nacos "$ASTER_REGISTRY_ADMIN_PASSWORD" 2>/dev/null); then
  post auth/users/admin "password=$ASTER_REGISTRY_ADMIN_PASSWORD" >/dev/null
  token=$(login nacos "$ASTER_REGISTRY_ADMIN_PASSWORD")
fi
get() {
  printf 'accessToken: %s\n' "$token" | curl -fsS --max-time 10 -H @- "$base/$1"
}
user=$ONES_DISCOVERY_USERNAME
ns=$ONES_DISCOVERY_NAMESPACE
if ! get console/namespaces | jq -e --arg id "$ns" 'any(.data[]; .namespace==$id)' >/dev/null; then
  post console/namespaces "accessToken=$token&customNamespaceId=$ns&namespaceName=$ns" | grep -qx true
fi
if ! login "$user" "$ONES_DISCOVERY_PASSWORD" >/dev/null 2>&1; then
  post auth/users "accessToken=$token&username=$user&password=$ONES_DISCOVERY_PASSWORD" | jq -e '.code==200' >/dev/null
fi
if ! get "auth/roles?pageNo=1&pageSize=100&username=$user&search=accurate" | jq -e --arg u "$user" 'any(.pageItems[]; .username==$u and .role=="ASTER")' >/dev/null; then
  post auth/roles "accessToken=$token&role=ASTER&username=$user" | jq -e '.code==200' >/dev/null
fi
if ! get 'auth/permissions?pageNo=1&pageSize=100&role=ASTER&search=accurate' | jq -e --arg r "$ns:*:*" 'any(.pageItems[]; .resource==$r and .action=="rw")' >/dev/null; then
  post auth/permissions "accessToken=$token&role=ASTER&resource=$ns:*:*&action=rw" | jq -e '.code==200' >/dev/null
fi
token=$(login "$user" "$ONES_DISCOVERY_PASSWORD")
get "ns/instance/list?namespaceId=$ns&groupName=ASTER&serviceName=aster.identity.http" | jq -e 'has("hosts")' >/dev/null
echo "Registry provisioned"

export MC_HOST_local="http://$MINIO_ROOT_USER:$MINIO_ROOT_PASSWORD@minio:9000"
export MC_CONFIG_DIR=/tmp/mc
mc mb --ignore-existing local/aster-files
cat >/tmp/files-policy.json <<'JSON'
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation","s3:ListBucketMultipartUploads"],"Resource":"arn:aws:s3:::aster-files"},
  {"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject","s3:ListMultipartUploadParts","s3:AbortMultipartUpload","s3:PutObjectTagging","s3:DeleteObjectTagging","s3:GetObjectTagging"],"Resource":"arn:aws:s3:::aster-files/files/*"}
]}
JSON
mc admin policy create local aster-files /tmp/files-policy.json >/dev/null
key=$ONES_FILESTORE_S3_ACCESS_KEY_ID
if ! mc admin user info local "$key" >/dev/null 2>&1; then
  mc admin user add local "$key" "$ONES_FILESTORE_S3_SECRET_ACCESS_KEY" >/dev/null
fi
if ! mc admin user info local "$key" --json | jq -e '.policyName=="aster-files"' >/dev/null; then
  mc admin policy attach local aster-files --user "$key" >/dev/null
fi
# MinIO uses its stale-upload timer instead of the AWS AbortIncompleteMultipartUpload
# lifecycle action. Keep the server's tag-based rule for completed pending objects.
jq -e '.Rules[] | select(.ID=="aster-incomplete") |
  .AbortIncompleteMultipartUpload.DaysAfterInitiation <= 2' /seed/lifecycle.json >/dev/null
jq '.Rules |= map(select(.ID=="aster-pending"))' /seed/lifecycle.json |
  mc ilm rule import local/aster-files
echo "Private object bucket provisioned"
