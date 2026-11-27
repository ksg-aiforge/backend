#!/usr/bin/env bash

set -euo pipefail

fail() {
  printf 'agent rollout: %s\n' "$*" >&2
  exit 1
}

: "${NAMESPACE:?Missing namespace}"
: "${PROJECT_NAME:?Missing agent release name}"
: "${HELM_TIMEOUT:?Missing rollout timeout}"

readonly capability_key=ai-forge/status-writer capability_value=events-v1
readonly tender_state_capability_key=ai-forge/list-unit-writer tender_state_capability_value=000015
readonly cutover_marker=ai-forge-agent-status-writer-cutover
readonly tender_state_marker=ai-forge-agent-tender-state-000015
readonly base_state_marker=ai-forge-agent-tender-state-000013
readonly full_reconcile_marker=ai-forge-agent-tender-state-000015-full

kube() {
  kubectl --namespace "$NAMESPACE" "$@"
}

deployment_uid() {
  jq -er --arg name "$PROJECT_NAME" '
    select(.metadata.name == $name and .metadata.labels["app.kubernetes.io/instance"] == $name) |
    .metadata.uid | strings | select(length > 0)
  '
}

owned_replica_sets() {
  local uid=$1
  jq -ce --arg uid "$uid" '[.items[] | select(any(.metadata.ownerReferences[]?;
    .kind == "Deployment" and .uid == $uid and .controller == true))]'
}

owned_pods() {
  local replica_set_uids=$1
  jq -r --argjson replicaSets "$replica_set_uids" '.items[] |
    select(any(.metadata.ownerReferences[]?; .kind == "ReplicaSet" and .controller == true and
      (.uid as $uid | $replicaSets | index($uid) != null))) |
    "pod/" + .metadata.name'
}

wait_for_deletion() {
  local pod
  while IFS= read -r pod; do
    [[ -z $pod ]] && continue
    kube wait --for=delete "$pod" --timeout="$HELM_TIMEOUT" >/dev/null ||
      fail "writer $pod did not terminate; rerun the deploy while the agent remains drained"
  done
}

record_full_reconcile() {
  local marker_json
  marker_json="$(kube get configmap "$full_reconcile_marker" --ignore-not-found -o json)" ||
    fail 'Full tender-state reconciliation marker is unavailable'
  if [[ -n $marker_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$marker_json") == pending ]] ||
      fail 'Full tender-state reconciliation marker is invalid'
    return 0
  fi
  kube create configmap "$full_reconcile_marker" --from-literal=state=pending >/dev/null ||
    fail 'Cannot record the pending full tender-state reconciliation'
}

prepare() {
  local marker_json pending=false reconcile_needed=true tender_state_json tender_state_complete=false base_state_json
  local deployment uid marker tender_state_capability replicas replica_sets replica_set_uids pods state
  marker_json="$(kube get configmap "$cutover_marker" --ignore-not-found -o json)" ||
    fail 'Status-writer cutover marker is unavailable'
  if [[ -n $marker_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$marker_json") == pending ]] ||
      fail 'Status-writer cutover marker is invalid'
    pending=true
    reconcile_needed=true
  fi

  tender_state_json="$(kube get configmap "$tender_state_marker" --ignore-not-found -o json)" ||
    fail 'Tender-state migration marker is unavailable'
  if [[ -n $tender_state_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$tender_state_json") == complete ]] ||
      fail 'Tender-state migration marker is invalid'
    tender_state_complete=true
  else
    reconcile_needed=true
  fi
  base_state_json="$(kube get configmap "$base_state_marker" --ignore-not-found -o json)" ||
    fail 'Base tender-state migration marker is unavailable'
  if ! $tender_state_complete && [[ -z $base_state_json ]]; then
    record_full_reconcile
  fi

  deployment="$(kube get deployment "$PROJECT_NAME" --ignore-not-found -o json)" ||
    fail 'Agent Deployment is unavailable'
  if [[ -z $deployment ]]; then
    if $tender_state_complete; then
      kube delete configmap "$tender_state_marker" >/dev/null ||
        fail 'Cannot invalidate the stale tender-state migration marker'
      reconcile_needed=true
    fi
    if $reconcile_needed; then printf 'restore-reconcile\n'; else printf 'restore\n'; fi
    return 0
  fi

  uid="$(deployment_uid <<<"$deployment")" || fail 'Agent Deployment identity is invalid'
  marker="$(jq -r --arg key "$capability_key" '.spec.template.metadata.annotations[$key] // ""' \
    <<<"$deployment")"
  tender_state_capability="$(jq -r --arg key "$tender_state_capability_key" \
    '.spec.template.metadata.annotations[$key] // ""' <<<"$deployment")"
  if $tender_state_complete && [[ $tender_state_capability != "$tender_state_capability_value" ]]; then
    kube delete configmap "$tender_state_marker" >/dev/null ||
      fail 'Cannot invalidate the stale tender-state migration marker'
    reconcile_needed=true
  fi
  if [[ $tender_state_capability != "$tender_state_capability_value" && $tender_state_capability != 000013 ]]; then
    record_full_reconcile
  fi
  replicas="$(jq -er '.spec.replicas | numbers | select(. >= 0)' <<<"$deployment")" ||
    fail 'Agent replica count is unavailable'
  if [[ $marker == "$capability_value" ]]; then
    if (( replicas > 0 )); then state=ready; else state=restore; fi
    if $reconcile_needed; then printf '%s-reconcile\n' "$state"; else printf '%s\n' "$state"; fi
    return 0
  fi

  if ! $pending; then
    kube create configmap "$cutover_marker" --from-literal=state=pending >/dev/null ||
      fail 'Cannot record the pending status-writer cutover'
    pending=true
    reconcile_needed=true
  fi

  replica_sets="$(kube get replicasets -l "app.kubernetes.io/instance=$PROJECT_NAME" -o json)" ||
    fail 'Agent ReplicaSets are unavailable'
  replica_set_uids="$(owned_replica_sets "$uid" <<<"$replica_sets" | jq -c '[.[].metadata.uid]')" ||
    fail 'Agent ReplicaSet ownership is unavailable'
  kube patch deployment "$PROJECT_NAME" --type=merge --patch '{"spec":{"replicas":0}}' >/dev/null ||
    fail 'Cannot drain the legacy writers'
  pods="$(kube get pods -l "app.kubernetes.io/instance=$PROJECT_NAME" -o json)" ||
    fail 'Agent pods are unavailable after drain'
  owned_pods "$replica_set_uids" <<<"$pods" | wait_for_deletion
  printf 'restore-reconcile\n'
}

verify() {
  local expected_image=$1 deployment uid image marker tender_state_capability
  local revision replica_sets owned current_uid old_uids pods old_pods current_pod

  kube rollout status deployment/"$PROJECT_NAME" --timeout="$HELM_TIMEOUT" >/dev/null ||
    fail 'Deployment rollout did not complete'
  deployment="$(kube get deployment "$PROJECT_NAME" -o json)" || fail 'Agent Deployment is unavailable'
  uid="$(deployment_uid <<<"$deployment")" || fail 'Agent Deployment identity is invalid'
  image="$(jq -er --arg name "$PROJECT_NAME" '[.spec.template.spec.containers[] |
    select(.name == $name and ((.args // []) | index("agent") != null))] |
    if length == 1 then .[0].image | strings | select(length > 0) else empty end' <<<"$deployment")" ||
    fail 'Agent writer image is unavailable'
  [[ $image == "$expected_image" ]] || fail 'Agent Deployment does not use the expected writer image'
  marker="$(jq -r --arg key "$capability_key" '.spec.template.metadata.annotations[$key] // ""' \
    <<<"$deployment")"
  [[ $marker == "$capability_value" ]] || fail 'Agent Deployment lacks the event-writer capability'
  tender_state_capability="$(jq -r --arg key "$tender_state_capability_key" \
    '.spec.template.metadata.annotations[$key] // ""' <<<"$deployment")"
  [[ $tender_state_capability == "$tender_state_capability_value" ]] ||
    fail 'Agent Deployment lacks the list-unit writer capability'
  revision="$(jq -er '.metadata.annotations["deployment.kubernetes.io/revision"] | strings | select(length > 0)' \
    <<<"$deployment")" || fail 'Agent Deployment revision is unavailable'

  replica_sets="$(kube get replicasets -l "app.kubernetes.io/instance=$PROJECT_NAME" -o json)" ||
    fail 'Agent ReplicaSets are unavailable'
  owned="$(owned_replica_sets "$uid" <<<"$replica_sets")" || fail 'Agent ReplicaSet ownership is unavailable'
  current_uid="$(jq -er --arg revision "$revision" '[.[] |
    select(.metadata.annotations["deployment.kubernetes.io/revision"] == $revision)] |
    if length == 1 then .[0].metadata.uid | strings | select(length > 0) else empty end' <<<"$owned")" ||
    fail 'Current agent ReplicaSet identity is unavailable'
  old_uids="$(jq -ce --arg current "$current_uid" '[.[] | .metadata.uid | select(. != $current)]' <<<"$owned")"

  pods="$(kube get pods -l "app.kubernetes.io/instance=$PROJECT_NAME" -o json)" || fail 'Agent pods are unavailable'
  current_pod="$(jq -er --arg uid "$current_uid" --arg name "$PROJECT_NAME" --arg image "$expected_image" '
    [.items[] | select(any(.metadata.ownerReferences[]?;
      .kind == "ReplicaSet" and .uid == $uid and .controller == true))] as $pods |
    if ($pods | length) == 1 and all($pods[];
      any(.spec.containers[]; .name == $name and .image == $image) and
      any(.status.containerStatuses[]?; .name == $name and .ready == true))
    then "pod/" + $pods[0].metadata.name else empty end' <<<"$pods")" ||
    fail 'Current agent pods do not run the ready expected writer image'
  old_pods="$(owned_pods "$old_uids" <<<"$pods")"
  wait_for_deletion <<<"$old_pods"
  printf '%s\n' "$current_pod"
}

reconcile() {
  local pod=$1 marker_json tender_state_json writer_pending=false tender_state_pending=false
  local -a reconcile_args=()
  local full_reconcile_json
  [[ $pod == pod/* ]] || fail 'Current writer pod identity is invalid'
  marker_json="$(kube get configmap "$cutover_marker" --ignore-not-found -o json)" ||
    fail 'Status-writer cutover marker is unavailable'
  if [[ -n $marker_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$marker_json") == pending ]] ||
      fail 'Status-writer cutover marker is invalid'
    writer_pending=true
  fi
  tender_state_json="$(kube get configmap "$tender_state_marker" --ignore-not-found -o json)" ||
    fail 'Tender-state migration marker is unavailable'
  if [[ -n $tender_state_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$tender_state_json") == complete ]] ||
      fail 'Tender-state migration marker is invalid'
  else
    tender_state_pending=true
    reconcile_args+=(--force)
  fi
  full_reconcile_json="$(kube get configmap "$full_reconcile_marker" --ignore-not-found -o json)" ||
    fail 'Full tender-state reconciliation marker is unavailable'
  if [[ -n $full_reconcile_json ]]; then
    [[ $(jq -r '.data.state // ""' <<<"$full_reconcile_json") == pending ]] ||
      fail 'Full tender-state reconciliation marker is invalid'
    reconcile_args+=(--full)
  fi
  kube exec "$pod" -c "$PROJECT_NAME" -- \
    ai-forge reconcile-tender-state --config /opt/ai-forge/agent.yaml "${reconcile_args[@]}" ||
    fail 'Tender state reconciliation failed; the transition remains pending'
  if $tender_state_pending; then
    kube create configmap "$tender_state_marker" --from-literal=state=complete >/dev/null ||
      fail 'Cannot record the completed tender-state migration; rerun the deploy'
  fi
  if $writer_pending; then
    kube delete configmap "$cutover_marker" >/dev/null ||
      fail 'Cannot clear the completed status-writer cutover marker; rerun the deploy'
  fi
  if [[ -n $full_reconcile_json ]]; then
    kube delete configmap "$full_reconcile_marker" >/dev/null ||
      fail 'Cannot clear the completed full tender-state reconciliation marker; rerun the deploy'
  fi
}

case ${1:-} in
  prepare) [[ $# -eq 1 ]] || fail 'usage: agent_rollout.sh prepare | verify IMAGE | reconcile POD'; prepare;;
  verify) [[ $# -eq 2 && -n $2 ]] || fail 'usage: agent_rollout.sh prepare | verify IMAGE | reconcile POD'; verify "$2";;
  reconcile) [[ $# -eq 2 && -n $2 ]] || fail 'usage: agent_rollout.sh prepare | verify IMAGE | reconcile POD'; reconcile "$2";;
  *) fail 'usage: agent_rollout.sh prepare | verify IMAGE | reconcile POD';;
esac
