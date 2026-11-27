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

verify_release() {
  local image=$1 deployment service ingress
  kubectl --namespace "$NAMESPACE" rollout status deployment/ai-forge-api --timeout="$HELM_TIMEOUT"
  deployment=$(kubectl --namespace "$NAMESPACE" get deployment ai-forge-api -o json) ||
    fail 'API Deployment is unavailable'
  jq -e --arg image "$image" --arg config "$API_CONFIG_NAME" '
    .spec.replicas >= 1 and .status.availableReplicas == .spec.replicas and
    ([.spec.template.spec.containers[] | select(.name == "ai-forge-api")] | length) == 1 and
    any(.spec.template.spec.containers[];
      .name == "ai-forge-api" and .image == $image) and
    any(.spec.template.spec.volumes[]; .name == "config" and .configMap.name == $config)
  ' <<<"$deployment" >/dev/null || fail 'API Deployment identity or availability mismatch'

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
}

[[ ${NAMESPACE:-} == ai-forge ]] || fail 'namespace must be ai-forge'
[[ ${CI_COMMIT_SHA:-} =~ ^[0-9a-f]{40}$ ]] || fail 'a full lowercase commit SHA is required'
[[ ${DOCKER_TAG:-} =~ ^[0-9a-f]{8}$ ]] || fail 'an eight-character lowercase image tag is required'
[[ ${API_CONFIG_NAME:-} =~ ^ai-forge-api-config-${CI_COMMIT_SHA:0:12}-[0-9a-f]{24}$ ]] ||
  fail 'missing versioned API ConfigMap artifact'
[[ -f ${API_VALUES_FILE:-} ]] || fail 'API Helm values are unavailable'
[[ ${CHART_VERSION_SELECTEL:-} == 0.1.7 ]] || fail 'API Helm chart version must be 0.1.7'
[[ ${API_CHART:-} == oci://* || -e ${API_CHART:-} ]] || fail 'API Helm chart is unavailable'
: "${HELM_TIMEOUT:?Missing Helm timeout}"

repository=
digest=
read_image
image="$repository:$DOCKER_TAG@$digest"

check_revision
helm upgrade --install ai-forge-api "$API_CHART" \
  --namespace "$NAMESPACE" \
  --version "$CHART_VERSION_SELECTEL" \
  --values "$API_VALUES_FILE" \
  --atomic --timeout "$HELM_TIMEOUT" --history-max 3 \
  --set-string "image.repository=$repository" \
  --set-string "image.tag=$DOCKER_TAG@$digest" \
  --set-string "volumes[0].configMap.name=$API_CONFIG_NAME"

verify_release "$image"
