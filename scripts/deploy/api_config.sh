#!/usr/bin/env bash

set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
chart="$root/scripts/deploy/api-config"

fail() {
  printf 'api config: %s\n' "$*" >&2
  exit 1
}

render() {
  local source=$1 commit=$2 output=$3 work
  [[ -s $source ]] || fail 'source agent config is required'
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || fail 'a full lowercase commit SHA is required'
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' RETURN
  if ! helm template ai-forge-api-config "$chart" \
    --namespace ai-forge \
    --values "$source" \
    --set-string "apiRelease.commitSHA=$commit" \
    --show-only templates/configmap.yaml >"$work/configmap.yaml" 2>"$work/helm.err"; then
    fail 'source agent config does not satisfy the API projection contract'
  fi
  [[ -s $work/configmap.yaml ]] || fail 'rendered API ConfigMap is empty'
  mv -- "$work/configmap.yaml" "$output"
}

manifest_name() {
  awk '$1 == "name:" {print $2; exit}' "$1"
}

manifest_hash() {
  awk '$1 == "ai-forge/config-sha256:" {gsub(/"/, "", $2); print $2; exit}' "$1"
}

verify_existing() {
  local object=$1 name=$2 hash=$3 stored_hash
  jq -e --arg name "$name" --arg namespace "$NAMESPACE" --arg commit "$CI_COMMIT_SHA" --arg hash "$hash" '
    .apiVersion == "v1" and .kind == "ConfigMap" and .immutable == true and
    .metadata.name == $name and .metadata.namespace == $namespace and
    .metadata.labels["app.kubernetes.io/managed-by"] == "ai-forge-ci" and
    .metadata.annotations["ai-forge/commit-sha"] == $commit and
    .metadata.annotations["ai-forge/config-sha256"] == $hash and
    (.data | keys) == ["api.yaml"] and ((.binaryData // {}) | length) == 0
  ' "$object" >/dev/null || fail 'existing API ConfigMap identity mismatch'
  stored_hash=$(jq -jr '.data["api.yaml"]' "$object" | sha256sum | cut -d ' ' -f 1)
  [[ $stored_hash == "$hash" ]] || fail 'existing API ConfigMap checksum mismatch'
}

publish() (
  local source=$1 work manifest name hash
  [[ ${NAMESPACE:-} == ai-forge ]] || fail 'namespace must be ai-forge'
  [[ ${CI_COMMIT_SHA:-} =~ ^[0-9a-f]{40}$ ]] || fail 'a full lowercase commit SHA is required'
  umask 077
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  manifest="$work/configmap.yaml"
  render "$source" "$CI_COMMIT_SHA" "$manifest"
  name=$(manifest_name "$manifest")
  hash=$(manifest_hash "$manifest")
  [[ $name =~ ^ai-forge-api-config-${CI_COMMIT_SHA:0:12}-[0-9a-f]{24}$ ]] || fail 'invalid API ConfigMap name'
  [[ $hash =~ ^[0-9a-f]{64}$ ]] || fail 'invalid API ConfigMap checksum'

  kubectl --namespace "$NAMESPACE" get configmap "$name" --ignore-not-found -o json >"$work/existing.json"
  if [[ ! -s $work/existing.json ]]; then
    kubectl --namespace "$NAMESPACE" create -f "$manifest" -o name >/dev/null
    kubectl --namespace "$NAMESPACE" get configmap "$name" --ignore-not-found -o json >"$work/existing.json"
  fi
  verify_existing "$work/existing.json" "$name" "$hash"
  printf '%s\n' "$name"
)

case ${1:-} in
  render)
    [[ $# == 4 ]] || fail 'usage: api_config.sh render SOURCE SHA OUTPUT'
    render "$2" "$3" "$4"
    ;;
  publish)
    [[ $# == 2 ]] || fail 'usage: api_config.sh publish SOURCE'
    publish "$2"
    ;;
  *) fail 'usage: api_config.sh render|publish' ;;
esac
