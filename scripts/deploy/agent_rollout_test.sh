#!/usr/bin/env bash

set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
export PATH="$fixture/bin:$PATH" AGENT_ROLLOUT_TEST_FIXTURE="$fixture"
export NAMESPACE=ai-forge PROJECT_NAME=ai-forge-agent HELM_TIMEOUT=5m
readonly old_image=registry.example.invalid/ai-forge-backend:old
readonly new_image=registry.example.invalid/ai-forge-backend:new
mkdir -p "$fixture/bin"

cat >"$fixture/bin/kubectl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$AGENT_ROLLOUT_TEST_FIXTURE/calls"
[[ "$1 $2" == '--namespace ai-forge' ]]
shift 2
case "$1 $2" in
  'get configmap')
    case $3 in
      ai-forge-agent-status-writer-cutover)
        [[ ${CUTOVER_PENDING:-false} == true ]] || exit 0
        jq -n --arg state "${CUTOVER_STATE:-pending}" --arg name "$3" \
          '{metadata:{name:$name},data:{state:$state}}'
        ;;
      ai-forge-agent-tender-state-000018)
        [[ ${TENDER_STATE_COMPLETE:-true} == true ]] || exit 0
        jq -n --arg state "${TENDER_STATE_STATE:-complete}" --arg name "$3" \
          '{metadata:{name:$name},data:{state:$state}}'
        ;;
      ai-forge-agent-tender-state-000013)
        [[ ${BASE_STATE_COMPLETE:-true} == true ]] || exit 0
        jq -n --arg name "$3" '{metadata:{name:$name},data:{state:"complete"}}'
        ;;
      ai-forge-agent-tender-state-000018-full)
        [[ ${FULL_RECONCILE_PENDING:-false} == true ]] || exit 0
        jq -n --arg name "$3" '{metadata:{name:$name},data:{state:"pending"}}'
        ;;
      *) exit 1;;
    esac
    ;;
  'get deployment')
    [[ ${DEPLOYMENT_PRESENT:-true} == true ]] || exit 0
    jq -n --arg image "${CURRENT_IMAGE:-registry.example.invalid/ai-forge-backend:old}" \
      --arg capability "${CAPABILITY:-}" --arg list_capability "${LIST_CAPABILITY-000018}" \
      --argjson replicas "${CURRENT_REPLICAS:-1}" \
      '{metadata:{name:"ai-forge-agent",uid:"deployment-uid",
        labels:{"app.kubernetes.io/instance":"ai-forge-agent"},
        annotations:{"deployment.kubernetes.io/revision":"9"}},
        spec:{replicas:$replicas,template:{metadata:{annotations:{}},spec:{containers:[
          {name:"metrics-sidecar",image:"sidecar:1"},
          {name:"ai-forge-agent",image:$image,args:["agent","--config","/opt/ai-forge/agent.yaml"]}
        ]}}}} |
        if $capability != "" then .spec.template.metadata.annotations["ai-forge/status-writer"]=$capability else . end |
        if $list_capability != "" then .spec.template.metadata.annotations["ai-forge/list-unit-writer"]=$list_capability else . end'
    ;;
  'get replicasets')
    jq -n '{items:[
      {metadata:{uid:"current-rs",ownerReferences:[{kind:"Deployment",uid:"deployment-uid",controller:true}],
        annotations:{"deployment.kubernetes.io/revision":"9"}}},
      {metadata:{uid:"old-rs",ownerReferences:[{kind:"Deployment",uid:"deployment-uid",controller:true}],
        annotations:{"deployment.kubernetes.io/revision":"8"}}}
    ]}'
    ;;
  'get pods')
    case ${PODS_MODE:-legacy} in
      none) jq -n '{items:[]}' ;;
      legacy) jq -n '{items:[
        {metadata:{name:"legacy-writer",ownerReferences:[{kind:"ReplicaSet",uid:"current-rs",controller:true}]}},
        {metadata:{name:"migration-hook",ownerReferences:[{kind:"Job",uid:"hook-job",controller:true}]}}
      ]}' ;;
      verify) jq -n --arg image "${CURRENT_IMAGE:-registry.example.invalid/ai-forge-backend:new}" \
        --argjson ready "${CURRENT_POD_READY:-true}" '{items:[
        {metadata:{name:"current-writer",ownerReferences:[{kind:"ReplicaSet",uid:"current-rs",controller:true}]},
          spec:{containers:[{name:"ai-forge-agent",image:$image}]},
          status:{containerStatuses:[{name:"ai-forge-agent",ready:$ready}]}},
        {metadata:{name:"old-writer",ownerReferences:[{kind:"ReplicaSet",uid:"old-rs",controller:true}]},
          spec:{containers:[{name:"ai-forge-agent",image:"registry.example.invalid/ai-forge-backend:old"}]},
          status:{containerStatuses:[{name:"ai-forge-agent",ready:true}]}},
        {metadata:{name:"migration-hook",ownerReferences:[{kind:"Job",uid:"hook-job",controller:true}]}}
      ]}' ;;
      *) exit 1;;
    esac
    ;;
  'patch deployment')
    [[ $3 == ai-forge-agent && $4 == --type=merge && $5 == --patch ]]
    [[ $6 == '{"spec":{"replicas":0}}' || $6 == '{"spec":{"replicas":1}}' ]]
    printf 'deployment.apps/ai-forge-agent patched\n'
    ;;
  'create configmap')
    case $3 in
      ai-forge-agent-status-writer-cutover)
        [[ $4 == --from-literal=state=pending ]]
        ;;
      ai-forge-agent-tender-state-000018)
        [[ $4 == --from-literal=state=complete ]]
        [[ ${TENDER_STATE_CREATE_READY:-true} == true ]]
        ;;
      ai-forge-agent-tender-state-000018-full)
        [[ $4 == --from-literal=state=pending ]]
        ;;
      *) exit 1;;
    esac
    printf 'configmap/%s created\n' "$3"
    ;;
  'delete configmap')
    case $3 in
      ai-forge-agent-status-writer-cutover) [[ ${MARKER_DELETE_READY:-true} == true ]] ;;
      ai-forge-agent-tender-state-000018) [[ ${TENDER_STATE_DELETE_READY:-true} == true ]] ;;
      ai-forge-agent-tender-state-000018-full) [[ ${FULL_RECONCILE_DELETE_READY:-true} == true ]] ;;
      *) exit 1;;
    esac
    printf 'configmap/%s deleted\n' "$3"
    ;;
  'exec pod/current-writer')
    [[ "$3 $4 $5 $6 $7 $8 $9" == '-c ai-forge-agent -- ai-forge reconcile-tender-state --config /opt/ai-forge/agent.yaml' ]]
    [[ ${RECONCILE_READY:-true} == true ]]
    ;;
  'rollout status')
    [[ ${ROLLOUT_READY:-true} == true ]]
    printf 'deployment "ai-forge-agent" successfully rolled out\n'
    ;;
  'wait --for=delete')
    [[ $3 != pod/migration-hook && $3 != pod/current-writer ]]
    [[ ${POD_DELETE_READY:-true} == true ]]
    printf '%s condition met\n' "$3"
    ;;
  *) exit 1;;
esac
MOCK
chmod +x "$fixture/bin/kubectl"

prepare() { bash "$root/scripts/deploy/agent_rollout.sh" prepare; }
verify() { bash "$root/scripts/deploy/agent_rollout.sh" verify "$new_image"; }
reconcile() { bash "$root/scripts/deploy/agent_rollout.sh" reconcile pod/current-writer; }
reset_calls() { : >"$fixture/calls"; }

reset_calls
[[ $(CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=legacy prepare) == restore-reconcile ]]
create_line=$(grep -Fn 'create configmap ai-forge-agent-status-writer-cutover --from-literal=state=pending' "$fixture/calls" | cut -d: -f1)
patch_line=$(grep -Fn 'patch deployment ai-forge-agent --type=merge --patch {"spec":{"replicas":0}}' "$fixture/calls" | cut -d: -f1)
(( create_line < patch_line ))
grep -Fqx -- '--namespace ai-forge patch deployment ai-forge-agent --type=merge --patch {"spec":{"replicas":0}}' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge wait --for=delete pod/legacy-writer --timeout=5m' "$fixture/calls"
if grep -Fq 'pod/migration-hook' "$fixture/calls"; then exit 1; fi

reset_calls
[[ $(CURRENT_IMAGE=$old_image CAPABILITY=events-v1 prepare) == ready-reconcile ]]
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

# Upgrading an existing 000015 writer requires a full product-state backfill.
reset_calls
[[ $(TENDER_STATE_COMPLETE=false CURRENT_IMAGE=$old_image CAPABILITY=events-v1 LIST_CAPABILITY=000015 prepare) == ready-reconcile ]]
grep -Fqx -- '--namespace ai-forge create configmap ai-forge-agent-tender-state-000018-full --from-literal=state=pending' "$fixture/calls"
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

# A retry after applying the new capability but before backfill completion must still reconcile in full.
reset_calls
[[ $(TENDER_STATE_COMPLETE=false CURRENT_IMAGE=$new_image CAPABILITY=events-v1 prepare) == ready-reconcile ]]
grep -Fqx -- '--namespace ai-forge create configmap ai-forge-agent-tender-state-000018-full --from-literal=state=pending' "$fixture/calls"

# The complete marker keeps normal releases on the cheap settings guard.
reset_calls
[[ $(TENDER_STATE_COMPLETE=true CURRENT_IMAGE=$old_image CAPABILITY=events-v1 prepare) == ready-reconcile ]]
if grep -Fq 'create configmap ai-forge-agent-tender-state-000018' "$fixture/calls"; then exit 1; fi

# Rollback to a writer without the 000018 capability invalidates the old completion proof.
reset_calls
[[ $(TENDER_STATE_COMPLETE=true CURRENT_IMAGE=$old_image CAPABILITY=events-v1 LIST_CAPABILITY= prepare) == ready-reconcile ]]
grep -Fqx -- '--namespace ai-forge delete configmap ai-forge-agent-tender-state-000018' "$fixture/calls"
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

# A predecessor without the list writer capability records a retry-safe full rebuild.
reset_calls
[[ $(TENDER_STATE_COMPLETE=false CURRENT_IMAGE=$old_image \
  CAPABILITY=events-v1 LIST_CAPABILITY= prepare) == ready-reconcile ]]
grep -Fqx -- '--namespace ai-forge create configmap ai-forge-agent-tender-state-000018-full --from-literal=state=pending' \
  "$fixture/calls"

reset_calls
TENDER_STATE_COMPLETE=false FULL_RECONCILE_PENDING=true reconcile
grep -Fq 'exec pod/current-writer -c ai-forge-agent -- ai-forge reconcile-tender-state --config /opt/ai-forge/agent.yaml --force --full' \
  "$fixture/calls"
grep -Fqx -- '--namespace ai-forge delete configmap ai-forge-agent-tender-state-000018-full' "$fixture/calls"

# If that forward rollout is interrupted, the absent marker keeps the next attempt pending without another delete.
reset_calls
[[ $(TENDER_STATE_COMPLETE=false CURRENT_IMAGE=$old_image CAPABILITY=events-v1 LIST_CAPABILITY= prepare) == ready-reconcile ]]
if grep -Fq 'delete configmap ai-forge-agent-tender-state-000018' "$fixture/calls"; then exit 1; fi

reset_calls
if TENDER_STATE_COMPLETE=true CURRENT_IMAGE=$old_image CAPABILITY=events-v1 LIST_CAPABILITY= \
  TENDER_STATE_DELETE_READY=false prepare; then exit 1; fi

reset_calls
if TENDER_STATE_COMPLETE=true TENDER_STATE_STATE=broken prepare; then exit 1; fi

reset_calls
[[ $(DEPLOYMENT_PRESENT=false prepare) == restore-reconcile ]]
grep -Fqx -- '--namespace ai-forge delete configmap ai-forge-agent-tender-state-000018' "$fixture/calls"
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

# A retry after a failed rollout remains safe: scale-to-zero is idempotent and there are no old pods left.
reset_calls
[[ $(CUTOVER_PENDING=true CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=none CURRENT_REPLICAS=0 prepare) == restore-reconcile ]]
grep -Fqx -- '--namespace ai-forge patch deployment ai-forge-agent --type=merge --patch {"spec":{"replicas":0}}' "$fixture/calls"
if grep -Fq 'create configmap' "$fixture/calls"; then exit 1; fi

# Helm applied the capability but left the externally drained replica count: retry restores it without another drain.
reset_calls
[[ $(CUTOVER_PENDING=true CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=none CURRENT_REPLICAS=0 prepare) == restore-reconcile ]]
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

# A failed atomic rollback restores the legacy template, but the durable marker forces another drain and reconcile.
reset_calls
[[ $(CUTOVER_PENDING=true CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=legacy prepare) == restore-reconcile ]]
grep -Fqx -- '--namespace ai-forge patch deployment ai-forge-agent --type=merge --patch {"spec":{"replicas":0}}' "$fixture/calls"

# A new writer from a failed job still requires reconcile even though no second drain is needed.
reset_calls
[[ $(CUTOVER_PENDING=true CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=none prepare) == ready-reconcile ]]
if grep -Fq ' patch deployment ' "$fixture/calls"; then exit 1; fi

reset_calls
[[ $(CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify verify) == pod/current-writer ]]
grep -Fqx -- '--namespace ai-forge rollout status deployment/ai-forge-agent --timeout=5m' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge wait --for=delete pod/old-writer --timeout=5m' "$fixture/calls"
if grep -Eq 'wait --for=delete pod/(current-writer|migration-hook)' "$fixture/calls"; then exit 1; fi

if CURRENT_IMAGE=$old_image CAPABILITY=events-v1 PODS_MODE=verify verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY= PODS_MODE=verify verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY=events-v1 LIST_CAPABILITY= PODS_MODE=verify verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify CURRENT_POD_READY=false verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify POD_DELETE_READY=false verify; then exit 1; fi
if CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=legacy POD_DELETE_READY=false prepare; then exit 1; fi

reset_calls
CUTOVER_PENDING=true reconcile
exec_line=$(grep -Fn 'exec pod/current-writer -c ai-forge-agent -- ai-forge reconcile-tender-state --config /opt/ai-forge/agent.yaml' "$fixture/calls" | cut -d: -f1)
delete_line=$(grep -Fn 'delete configmap ai-forge-agent-status-writer-cutover' "$fixture/calls" | cut -d: -f1)
(( exec_line < delete_line ))

# When both cutovers are pending the expensive command runs once and completes both markers.
reset_calls
CUTOVER_PENDING=true TENDER_STATE_COMPLETE=false reconcile
[[ $(grep -Fc 'exec pod/current-writer' "$fixture/calls") == 1 ]]
state_exec_line=$(grep -Fn 'exec pod/current-writer' "$fixture/calls" | cut -d: -f1)
state_complete_line=$(grep -Fn 'create configmap ai-forge-agent-tender-state-000018 --from-literal=state=complete' "$fixture/calls" | cut -d: -f1)
writer_delete_line=$(grep -Fn 'delete configmap ai-forge-agent-status-writer-cutover' "$fixture/calls" | cut -d: -f1)
(( state_exec_line < state_complete_line && state_exec_line < writer_delete_line ))

# A standalone 000018 transition needs no legacy marker or writer drain.
reset_calls
CUTOVER_PENDING=false TENDER_STATE_COMPLETE=false reconcile
grep -Fq 'exec pod/current-writer' "$fixture/calls"
grep -Fq 'create configmap ai-forge-agent-tender-state-000018 --from-literal=state=complete' "$fixture/calls"
if grep -Fq 'delete configmap ai-forge-agent-status-writer-cutover' "$fixture/calls"; then exit 1; fi

reset_calls
if CUTOVER_PENDING=false TENDER_STATE_COMPLETE=false TENDER_STATE_CREATE_READY=false reconcile; then exit 1; fi
grep -Fq 'exec pod/current-writer' "$fixture/calls"

reset_calls
if CUTOVER_PENDING=false TENDER_STATE_COMPLETE=false RECONCILE_READY=false reconcile; then exit 1; fi
if grep -Fq 'create configmap ai-forge-agent-tender-state-000018' "$fixture/calls"; then exit 1; fi

reset_calls
CUTOVER_PENDING=false TENDER_STATE_COMPLETE=true reconcile
grep -Fq 'exec pod/current-writer' "$fixture/calls"
if grep -Eq ' (create|delete) configmap ' "$fixture/calls"; then exit 1; fi

reset_calls
if CUTOVER_PENDING=true RECONCILE_READY=false reconcile; then exit 1; fi
if grep -Fq 'delete configmap' "$fixture/calls"; then exit 1; fi

reset_calls
if CUTOVER_PENDING=true MARKER_DELETE_READY=false reconcile; then exit 1; fi
grep -Fq 'exec pod/current-writer' "$fixture/calls"
grep -Fq 'delete configmap ai-forge-agent-status-writer-cutover' "$fixture/calls"

reset_calls
if CUTOVER_PENDING=true CUTOVER_STATE=broken reconcile; then exit 1; fi

python3 - "$root/.helm/values.ai-forge.agent.yaml" <<'PYTHON'
import sys, yaml
values = yaml.safe_load(open(sys.argv[1], encoding='utf-8'))
assert values['podAnnotations'] == {
    'ai-forge/status-writer': 'events-v1',
    'ai-forge/list-unit-writer': '000018',
}
PYTHON

printf 'Agent rollout tests passed\n'
