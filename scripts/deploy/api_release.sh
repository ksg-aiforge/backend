#!/usr/bin/env bash

set -euo pipefail

fail() {
  printf 'api release: %s\n' "$*" >&2
  exit 1
}

check_revision() {
  local live
  live=$(git ls-remote --exit-code origin "refs/heads/${CI_DEFAULT_BRANCH:?}" 2>/dev/null) ||
    fail 'cannot verify the current default-branch revision'
  [[ ${live%%$'\t'*} == "$CI_COMMIT_SHA" ]] ||
    fail 'this pipeline has been superseded by a newer default-branch revision'
}

read_image() {
  [[ -s catalog-image-repository.txt && -s catalog-image.json ]] || fail 'missing image build artifacts'
  repository=$(<catalog-image-repository.txt)
  digest=$(jq -er '."containerimage.digest" | strings' catalog-image.json) || fail 'invalid image digest artifact'
  [[ $repository =~ ^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+$ ]] || fail 'invalid image repository artifact'
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail 'invalid image digest artifact'
}

read_api_ready() {
  # Keep kubectl's in-cluster config fallback enabled.
  timeout 10 kubectl --namespace "$NAMESPACE" get --raw \
    "/api/v1/namespaces/$NAMESPACE/services/ai-forge-api:health/proxy/health/ready"
}

verify_release() {
  local image=$1 digest=$2 deployment deployment_uid revision replica_sets current_rs
  local current_rs_name current_rs_uid pods service ingress ready
  kubectl --namespace "$NAMESPACE" rollout status deployment/ai-forge-api --timeout="$HELM_TIMEOUT"
  deployment=$(kubectl --namespace "$NAMESPACE" get deployment ai-forge-api -o json) ||
    fail 'API Deployment is unavailable'
  jq -e --arg image "$image" --arg config "$API_CONFIG_NAME" --arg shared "$PLATFORM_CONFIG_NAME" '
    .spec.replicas >= 1 and .status.availableReplicas == .spec.replicas and
    ([.spec.template.spec.containers[] | select(.name == "ai-forge-api")] | length) == 1 and
    any(.spec.template.spec.containers[];
      .name == "ai-forge-api" and .image == $image) and
    any(.spec.template.spec.volumes[]; .name == "config" and .configMap.name == $config) and
    any(.spec.template.spec.volumes[]; .name == "shared-config" and .configMap.name == $shared)
  ' <<<"$deployment" >/dev/null || fail 'API Deployment identity or availability mismatch'

  deployment_uid=$(jq -er '.metadata.uid | strings | select(length > 0)' <<<"$deployment") ||
    fail 'API Deployment UID is unavailable'
  revision=$(jq -er '.metadata.annotations["deployment.kubernetes.io/revision"] | strings | select(length > 0)' \
    <<<"$deployment") || fail 'API Deployment revision is unavailable'
  replica_sets=$(kubectl --namespace "$NAMESPACE" get replicasets \
    -l app.kubernetes.io/instance=ai-forge-api -o json) || fail 'API ReplicaSets are unavailable'
  current_rs=$(jq -cer --arg deployment_uid "$deployment_uid" --arg revision "$revision" --arg image "$image" '
    [.items[] | select(
      any(.metadata.ownerReferences[]?;
        .kind == "Deployment" and .name == "ai-forge-api" and .uid == $deployment_uid and .controller == true)) |
      select(.metadata.annotations["deployment.kubernetes.io/revision"] == $revision) |
      select(.spec.replicas >= 1 and .status.readyReplicas == .spec.replicas) |
      select(any(.spec.template.spec.containers[]?; .name == "ai-forge-api" and .image == $image))] |
    if length == 1 then .[0] else empty end
  ' <<<"$replica_sets") || fail 'current API ReplicaSet identity or readiness mismatch'
  current_rs_name=$(jq -er '.metadata.name | strings | select(length > 0)' <<<"$current_rs") ||
    fail 'current API ReplicaSet name is unavailable'
  current_rs_uid=$(jq -er '.metadata.uid | strings | select(length > 0)' <<<"$current_rs") ||
    fail 'current API ReplicaSet UID is unavailable'
  pods=$(kubectl --namespace "$NAMESPACE" get pods \
    -l app.kubernetes.io/instance=ai-forge-api -o json) || fail 'API pods are unavailable'
  jq -e --arg rs_name "$current_rs_name" --arg rs_uid "$current_rs_uid" --arg digest "$digest" '
    [.items[] | select(
      any(.metadata.ownerReferences[]?;
        .kind == "ReplicaSet" and .name == $rs_name and .uid == $rs_uid and .controller == true)) |
      select(.status.phase == "Running") |
      select(any(.status.conditions[]?; .type == "Ready" and .status == "True")) |
      .status.containerStatuses[]? | select(.name == "ai-forge-api")] as $ready |
    ($ready | length) > 0 and
    all($ready[]; .ready == true and (.imageID | strings | endswith($digest)))
  ' <<<"$pods" >/dev/null || fail 'Ready API pod image digest mismatch'

  service=$(kubectl --namespace "$NAMESPACE" get service ai-forge-api -o json) ||
    fail 'API Service is unavailable'
  jq -e '
    any(.spec.ports[]; .name == "http" and .port == 8080 and .targetPort == "http") and
    any(.spec.ports[]; .name == "health" and .port == 8081 and .targetPort == "health") and
    any(.spec.ports[]; .name == "metrics" and .port == 9090 and .targetPort == "metrics")
  ' <<<"$service" >/dev/null || fail 'API Service ports mismatch'

  ingress=$(kubectl --namespace "$NAMESPACE" get ingress ai-forge-api -o json) ||
    fail 'API Ingress is unavailable'
  jq -e '
    .metadata.annotations["cert-manager.io/cluster-issuer"] == "letsencrypt-prod" and
    any(.spec.rules[];
      .host == "api.softline.ksg.rocks" and
      any(.http.paths[]; .backend.service.name == "ai-forge-api" and .backend.service.port.number == 8080)) and
    any(.spec.tls[];
      .secretName == "api-softline-ksg-rocks-tls" and (.hosts | index("api.softline.ksg.rocks") != null))
  ' <<<"$ingress" >/dev/null || fail 'API Ingress identity mismatch'

  if ! ready=$(read_api_ready); then
    sleep 10
    ready=$(read_api_ready) || fail 'API readiness check is unavailable'
  fi
  [[ $ready == ok ]] || fail 'API readiness response mismatch'
}

[[ ${NAMESPACE:-} == ai-forge ]] || fail 'namespace must be ai-forge'
[[ ${CI_COMMIT_SHA:-} =~ ^[0-9a-f]{40}$ ]] || fail 'a full lowercase commit SHA is required'
[[ ${DOCKER_TAG:-} =~ ^[0-9a-f]{8}$ ]] || fail 'an eight-character lowercase image tag is required'
[[ ${API_CONFIG_NAME:-} =~ ^ai-forge-api-config-${CI_COMMIT_SHA:0:12}-[0-9a-f]{24}$ ]] ||
  fail 'missing versioned API ConfigMap artifact'
[[ ${PLATFORM_CONFIG_NAME:-} =~ ^ai-forge-agent-config-[0-9a-f]{24}$ ]] ||
  fail 'missing shared agent ConfigMap artifact'
[[ -f ${API_VALUES_FILE:-} ]] || fail 'API Helm values are unavailable'
[[ ${CHART_VERSION_SELECTEL:-} == 0.1.7 ]] || fail 'API Helm chart version must be 0.1.7'
[[ ${API_CHART:-} == oci://* || -e ${API_CHART:-} ]] || fail 'API Helm chart is unavailable'
: "${HELM_TIMEOUT:?Missing Helm timeout}"

repository=
digest=
read_image
image="$repository:$DOCKER_TAG"

check_revision
helm upgrade --install ai-forge-api "$API_CHART" \
  --namespace "$NAMESPACE" \
  --version "$CHART_VERSION_SELECTEL" \
  --values "$API_VALUES_FILE" \
  --atomic --timeout "$HELM_TIMEOUT" --history-max 3 \
  --set-string "image.repository=$repository" \
  --set-string "image.tag=$DOCKER_TAG" \
  --set-string "volumes[0].configMap.name=$API_CONFIG_NAME" \
  --set-string "volumes[2].configMap.name=$PLATFORM_CONFIG_NAME"

verify_release "$image" "$digest"
