#!/usr/bin/env bash
# Offline checks only. Do not create resources or render any generated keys.
set -euo pipefail
cd "$(dirname "$0")/../.."
for f in deploy/docker/*.sh deploy/all/*.sh deploy/media/launcher/*.sh scripts/media-test/*.sh; do bash -n "$f"; done
# Exercise default selection with only this checkout. A sibling must never supply build inputs.
for f in compose.yaml api/gateway.sha256 tools/protogen/revision deploy/docker/{gateway-source.sh,gateway.lock,gateway.Dockerfile,gateway.Dockerfile.dockerignore} deploy/docker/backend.Dockerfile deploy/all/{Dockerfile,Dockerfile.dockerignore,credentials.sh,prepare.sh,provision.sh} deploy/postgres/provision-runtime.sql; do
  [[ -f $f && ! -L $f ]] || { echo "Missing local build input: $f" >&2; exit 1; }
done
if grep -rilE --exclude="*.md" 'aster[-]infra|[.]infra/' .github/workflows Makefile scripts deploy compose.yaml go.mod tools.mod api cmd internal pkg test tools; then
  echo "Unexpected dependency on the operations checkout" >&2
  exit 1
fi
docker compose --profile media config --format json | jq -e '
  .services["media-jobs"] | .profiles == ["media"] and .command == ["run-media-jobs"] and
  (.volumes | any(.target=="/media" and .read_only and (.bind.create_host_path|not)))' >/dev/null
docker compose config --format json --no-path-resolution | jq -e '
  .name == "aster-all" and .volumes.postgres_data.name == "aster-all_postgres_data" and
  ([.services[].volumes[]?] | all(.type == "volume")) and
  (.services | to_entries | all(
    ((.value.build.additional_contexts // {}) | length == 0) and
    (if .key == "credentials" or .key == "provision" then
      .value.build.context == "./deploy" and .value.build.dockerfile == "all/Dockerfile"
    elif (.key == "postgres" or .key == "nacos" or .key == "minio" or .key == "kafka" or .key == "kafka-init") then
      .value.image != null and .value.build == null
    elif (.key|endswith("-gateway")) then .value.build.context == "." and .value.build.dockerfile == "deploy/docker/gateway.Dockerfile"
    else .value.build.context == "." and .value.build.dockerfile == "deploy/docker/backend.Dockerfile" end)
  )) and
  .networks.services.internal and
  (.networks.services.ipam.config[0].ip_range == "172.28.145.128/25") and
  (.services | keys == ([
    "credentials","migrate","provision","tenant","kafka-init",
    "postgres","nacos","kafka","minio",
    "business-gateway","openapi-gateway","identity","project","workitem","planning","insights",
    "workflow-jobs","automation","deliver-events","file-jobs","relay-messages"
  ] | sort)) and
  (.services | to_entries | all(
    if .key=="business-gateway" or .key=="openapi-gateway" or .key=="minio" then
      (.value.ports | length==1 and all(.host_ip=="127.0.0.1"))
    else (.value.ports // [] | length==0) end
  )) and
  (.services.migrate.environment.ONES_MIGRATION_SCHEMA == "public" and
   .services.provision.environment.ONES_MIGRATION_SCHEMA == .services.migrate.environment.ONES_MIGRATION_SCHEMA) and
  (.services | to_entries | map(select(.value.environment.ONES_DISCOVERY_MODE=="dynamic")) |
    length==7 and all(.value.environment.ONES_DISCOVERY_ADDR=="nacos:8848" and
      (.value.environment|keys|all(test("^ONES_(IDENTITY|PROJECT|WORKITEM|PLANNING|INSIGHTS)_URL$")|not)) and
      .value.build.args.ASTER_COMMAND==.key and (.value.healthcheck.test[-1]|endswith("/healthz")) and
      (.value.volumes | all(.read_only)) and
      (if (.key|endswith("-gateway")) then (.value.volumes|map(.source)==["sdk"]) else
       .key as $service | (.value.volumes|any(.target=="/rpc")) and
       ([.value.volumes[] | select(.target=="/secrets/db" or .source=="database" or (.source|endswith("_db"))) | .source]
          == [$service + "_db"]) and
       (.value.volumes|any(.target=="/secrets/db")) end))) and
  (.services.credentials.volumes | [ .[] | select(.source|endswith("_db")) ] |
    length==6 and all(.target==("/db/" + (.source|rtrimstr("_db")))) and any(.source=="relay_db")) and
  (.services | [.["workflow-jobs"],.automation,.["deliver-events"],.["file-jobs"]]
    | all(.depends_on.tenant.condition=="service_completed_successfully" and
          (.volumes|any(.source=="database" and .target=="/secrets/db" and .read_only)))
      and (map(.command[0])|sort)==(["run-workflow-jobs","run-automation","deliver-events","run-file-jobs"]|sort)) and
  (.services["relay-messages"] |
    .command==["relay-messages"] and
    .depends_on.tenant.condition=="service_completed_successfully" and
    .depends_on["kafka-init"].condition=="service_completed_successfully" and
    .environment.ONES_KAFKA_BROKERS=="kafka:19092" and
    (.environment|keys|map(select(startswith("ONES_KAFKA_")))==["ONES_KAFKA_BROKERS"]) and
    (.volumes|length==1 and all(.source=="relay_db" and .target=="/secrets/db" and .read_only))) and
  ([.services | to_entries[] | select(any(.value.volumes[]?; .source=="relay_db")) | .key] | sort == ["credentials","relay-messages"]) and
  (.services["kafka-init"].command[0] as $init |
    ["identity","project","workitem","planning","insights","project-stream"] |
    all(. as $domain | $init | contains("aster." + $domain + ".v1"))) and
  (.services | [.project,.workitem,.planning,.["workflow-jobs"],.["file-jobs"]] | all(
    .environment.ONES_FILESTORE_S3_ENDPOINT=="http://minio:9000" and
    .environment.ONES_FILESTORE_S3_PUBLIC_ENDPOINT=="http://127.0.0.1:19000"))
' >/dev/null
echo "Full local stack and optional media profile validated"
