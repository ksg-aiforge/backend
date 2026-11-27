#!/usr/bin/env bash

set -euo pipefail

fail() {
  printf 'agent rollout: %s\n' "$*" >&2
  exit 1
}

: "${NAMESPACE:?Missing namespace}"
: "${PROJECT_NAME:?Missing agent release name}"
: "${HELM_TIMEOUT:?Missing rollout timeout}"

kubectl --namespace "$NAMESPACE" rollout status deployment/"$PROJECT_NAME" --timeout="$HELM_TIMEOUT" ||
  fail 'Deployment rollout did not complete'
deployment_uid="$(kubectl --namespace "$NAMESPACE" get deployment "$PROJECT_NAME" \
  -o jsonpath='{.metadata.uid}')"
revision="$(kubectl --namespace "$NAMESPACE" get deployment "$PROJECT_NAME" \
  -o jsonpath='{.metadata.annotations.deployment\.kubernetes\.io/revision}')"
[[ -n $deployment_uid && -n $revision ]] || fail 'Deployment identity is unavailable'

replica_sets="$(kubectl --namespace "$NAMESPACE" get replicasets \
  -l "app.kubernetes.io/instance=$PROJECT_NAME" -o json)" || fail 'ReplicaSets are unavailable'
current_hash="$(jq -er --arg uid "$deployment_uid" --arg revision "$revision" '
  [.items[] | select(any(.metadata.ownerReferences[]?;
    .kind == "Deployment" and .uid == $uid and .controller == true)) |
    select(.metadata.annotations["deployment.kubernetes.io/revision"] == $revision)] |
  if length == 1 then .[0].metadata.labels["pod-template-hash"] else empty end
' <<<"$replica_sets")" || fail 'current ReplicaSet identity is unavailable'

old_pods="$(kubectl --namespace "$NAMESPACE" get pods \
  -l "app.kubernetes.io/instance=$PROJECT_NAME,pod-template-hash!=$current_hash" -o name)" ||
  fail 'old agent pods are unavailable'
for pod in $old_pods; do
  kubectl --namespace "$NAMESPACE" wait --for=delete "$pod" --timeout="$HELM_TIMEOUT" ||
    fail "old writer $pod did not terminate"
done
