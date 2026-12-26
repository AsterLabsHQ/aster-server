#!/usr/bin/env bash
# Offline checks of the chart. Needs Helm 3, yq 4 and jq.
set -euo pipefail
cd "$(dirname "$0")/../.."
chart=deploy/helm/aster-server
cmp deploy/postgres/provision-runtime.sql "$chart/files/provision-runtime.sql"
render() { helm template aster "$chart" --namespace aster -f "$chart/ci/$1.yaml" | yq -o=json -I=0 'select(. != null)' | jq -s .; }
fails() { # the message, then settings
  local want=$1 out
  shift
  if out=$(helm template aster "$chart" --namespace aster "$@" 2>&1); then echo "Accepted: $*" >&2; exit 1; fi
  grep -qF "$want" <<<"$out" || { echo "$out" >&2; exit 1; }
}
for values in minimal full; do helm lint --quiet --strict "$chart" -f "$chart/ci/$values.yaml"; done

# Rules that every pod keeps.
for values in minimal full; do
  render "$values" | jq -e '
    [.[] | select(.kind == "Deployment" or .kind == "Job") | .spec.template.spec] as $pods |
    ($pods | length > 0) and
    ($pods | all(.securityContext.runAsNonRoot and .enableServiceLinks == false and
      ([.containers[], (.initContainers // [])[]] | all(
        .securityContext.readOnlyRootFilesystem and .securityContext.allowPrivilegeEscalation == false and
        .securityContext.capabilities.drop == ["ALL"] and .resources.limits.memory != null and
        ([.env[].name] | length == (unique | length)))))) and
    ([.[] | select(.kind == "Secret")] | length == 0)' >/dev/null || { echo "A pod breaks the common rules: $values" >&2; exit 1; }
done

# Names, ports, accounts and certificates that the programs rely on.
render minimal | jq -e '
  . as $all | {identity: 8101, project: 8102, workitem: 8103, planning: 8104, insights: 8105} as $ports |
  def one($kind; $name): [$all[] | select(.kind == $kind and .metadata.name == $name)] | if length == 1 then .[0] else error("\($kind) \($name)") end;
  def env($pod; $name): [$pod.containers[0].env[] | select(.name == $name)][0];
  ($ports | to_entries | all(.key as $svc | .value as $port |
    one("Deployment"; $svc).spec.template.spec as $pod | one("Certificate"; $svc).spec as $cert |
    $pod.serviceAccountName == $svc and
    $pod.automountServiceAccountToken == ($svc != "identity") and
    $pod.terminationGracePeriodSeconds == 40 and
    $pod.containers[0].ports[0].containerPort == $port and
    env($pod; "ONES_\($svc | ascii_upcase)_ADDR").value == "0.0.0.0:\($port)" and
    env($pod; "ONES_DISCOVERY_MODE").value == "k8s" and
    env($pod; "ONES_DATABASE_URL").valueFrom.secretKeyRef.name == "aster-db-\($svc)" and
    $cert.uris == ["spiffe://aster.local/ns/aster/sa/\($svc)"] and
    ($cert.dnsNames | contains(["\($svc).aster.svc"]) and (contains(["aster.identity"]) == ($svc == "identity"))) and
    ($cert.usages | contains(["server auth", "client auth"])) and
    one("Service"; $svc).spec.ports[0] == {name: "https", port: 8443, targetPort: "https"} and
    one("NetworkPolicy"; $svc).spec.policyTypes == ["Ingress"])) and
  (one("Service"; "identity").spec.ports[1] == {name: "grpcs", port: 9101, targetPort: "grpcs"}) and
  ([$all[] | select(.kind == "RoleBinding") | .subjects[].name] | sort == ["insights", "planning", "project", "workitem"]) and
  ([$all[] | select(.kind == "Deployment" and .metadata.labels["app.kubernetes.io/component"] == "worker") | .metadata.name] | sort ==
    ["automation", "deliver-events", "workflow-jobs"])' >/dev/null || { echo "The rendered services do not match the programs" >&2; exit 1; }

# Longer requests extend the grace period, and only the event workers read Kafka secrets.
render full | jq -e '
  ([.[] | select(.kind == "Deployment" and .metadata.name == "insights")][0].spec.template.spec.terminationGracePeriodSeconds == 60) and
  ([.[] | select(.kind == "Deployment" and any(.spec.template.spec.volumes[]; .name == "kafka")) | .metadata.name] | sort ==
    ["project-events", "relay-events"]) and
  ([.[] | select(.kind == "Deployment")] | all(.metadata.name as $name |
    any(.spec.template.spec.containers[0].env[]; .name == "ONES_OTEL_SERVICE_NAME" and .value == "ones-\($name)")))' >/dev/null || { echo "The full configuration is wrong" >&2; exit 1; }

fails "primaryDomain is required" --set tls.issuerRef.name=ca
fails "tls.issuerRef.name is required" --set primaryDomain=aster.example.invalid
fails "workers.file-jobs needs fileStore.enabled" -f "$chart/ci/minimal.yaml" --set workers.file-jobs.enabled=true
fails "kafka.brokers is required" -f "$chart/ci/minimal.yaml" --set workers.relay-events.enabled=true
echo "Helm chart checked"
