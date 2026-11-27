#!/usr/bin/env bash
set -euo pipefail

die() { printf '%s\n' "$*" >&2; exit 1; }
# Client config overrides such as --request-timeout prevent in-cluster fallback.
kube() { kubectl --namespace "$NAMESPACE" "$@"; }

check_legacy() {
  local deployment replicasets legacy=ai-forge-catalog
  deployment=$(kube get deployment "$legacy" --ignore-not-found -o json)
  if [[ -n $deployment ]]; then
    jq -e '(.status.observedGeneration == .metadata.generation)
      and (.spec.replicas == 0) and ((.status.replicas // 0) == 0)
      and ((.status.readyReplicas // 0) == 0) and ((.status.availableReplicas // 0) == 0)' \
      <<< "$deployment" >/dev/null || die 'The legacy catalog Deployment has not stopped'
  fi

  replicasets=$(kube get replicasets -o json | jq -ce --arg legacy "$legacy" '
    .items | select(type == "array") | [ .[]
      | select(any(.metadata.ownerReferences[]?; .controller and .kind == "Deployment" and .name == $legacy))
      | .metadata.uid ]')
  # Keep recognizing orphaned pods if the Deployment or ReplicaSet was already removed.
  kube get pods -o json | jq -e --arg legacy "$legacy" --argjson replicasets "$replicasets" '
    def legacy_pod:
      (.metadata.labels["app.kubernetes.io/instance"] == $legacy and .metadata.labels["app.kubernetes.io/name"] == $legacy)
      or any(.metadata.ownerReferences[]?;
        .controller and .kind == "ReplicaSet"
        and ((.uid as $uid | $replicasets | index($uid)) != null or (.name | startswith($legacy + "-"))));
    .items | type == "array" and all(.[]; .status.phase == "Succeeded" or .status.phase == "Failed" or (legacy_pod | not))' \
    >/dev/null || die 'Cannot rule out nonterminal pods of the legacy catalog Deployment'
}

check_index_start() {
  kube get statefulset ai-forge-meilisearch -o json | jq -e '
    .status.observedGeneration == .metadata.generation and .spec.replicas > 0 and
    .status.readyReplicas == .spec.replicas and .status.updatedReplicas == .spec.replicas
  ' >/dev/null || die 'Wait for the Meilisearch rollout before indexing'
  kube get deployment ai-forge-agent -o json | jq -e --arg config "$PLATFORM_CONFIG_NAME" --arg tag "${DOCKER_TAG:?}" '
    .status.observedGeneration == .metadata.generation and
    .status.updatedReplicas == .spec.replicas and
    .status.replicas == .spec.replicas and
    any(.spec.template.spec.containers[]; .args[0] == "agent" and (.image | endswith(":" + $tag))) and
    any(.spec.template.spec.volumes[]; .name == "config" and .configMap.name == $config)
  ' >/dev/null || die 'Agent rollout or mounted configuration does not match this release'
  check_legacy
  kube get jobs -l app.kubernetes.io/component=import -o json | jq -e '
    (.items | type == "array") and all(.items[]; any(.status.conditions[]?; .status == "True" and (.type == "Complete" or .type == "Failed")))
  ' >/dev/null || die 'Finish the catalog import before indexing'
}
