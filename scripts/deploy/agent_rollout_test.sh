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
  'get deployment')
    [[ ${DEPLOYMENT_PRESENT:-true} == true ]] || exit 0
    jq -n --arg image "${CURRENT_IMAGE:-registry.example.invalid/ai-forge-backend:old}" \
      --arg capability "${CAPABILITY:-}" --argjson replicas "${CURRENT_REPLICAS:-1}" \
      '{metadata:{name:"ai-forge-agent",uid:"deployment-uid",
        labels:{"app.kubernetes.io/instance":"ai-forge-agent"},
        annotations:{"deployment.kubernetes.io/revision":"9"}},
        spec:{replicas:$replicas,template:{metadata:{annotations:{}},spec:{containers:[
          {name:"metrics-sidecar",image:"sidecar:1"},
          {name:"ai-forge-agent",image:$image,args:["agent","--config","/opt/ai-forge/agent.yaml"]}
        ]}}}} | if $capability == "" then . else
          .spec.template.metadata.annotations["ai-forge/status-writer"]=$capability end'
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
  'scale deployment/ai-forge-agent')
    [[ $3 == --replicas=0 || $3 == --replicas=1 ]]
    printf 'deployment.apps/ai-forge-agent scaled\n'
    ;;
  'rollout status') [[ ${ROLLOUT_READY:-true} == true ]];;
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
reset_calls() { : >"$fixture/calls"; }

reset_calls
[[ $(CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=legacy prepare) == restore ]]
grep -Fqx -- '--namespace ai-forge scale deployment/ai-forge-agent --replicas=0' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge wait --for=delete pod/legacy-writer --timeout=5m' "$fixture/calls"
if grep -Fq 'pod/migration-hook' "$fixture/calls"; then exit 1; fi

reset_calls
[[ $(CURRENT_IMAGE=$old_image CAPABILITY=events-v1 prepare) == ready ]]
if grep -Fq ' scale ' "$fixture/calls"; then exit 1; fi

reset_calls
[[ $(DEPLOYMENT_PRESENT=false prepare) == restore ]]
if grep -Fq ' scale ' "$fixture/calls"; then exit 1; fi

# A retry after a failed rollout remains safe: scale-to-zero is idempotent and there are no old pods left.
reset_calls
[[ $(CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=none CURRENT_REPLICAS=0 prepare) == restore ]]
grep -Fqx -- '--namespace ai-forge scale deployment/ai-forge-agent --replicas=0' "$fixture/calls"

# Helm applied the capability but left the externally drained replica count: retry restores it without another drain.
reset_calls
[[ $(CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=none CURRENT_REPLICAS=0 prepare) == restore ]]
if grep -Fq ' scale ' "$fixture/calls"; then exit 1; fi

reset_calls
CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify verify
grep -Fqx -- '--namespace ai-forge rollout status deployment/ai-forge-agent --timeout=5m' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge wait --for=delete pod/old-writer --timeout=5m' "$fixture/calls"
if grep -Eq 'wait --for=delete pod/(current-writer|migration-hook)' "$fixture/calls"; then exit 1; fi

if CURRENT_IMAGE=$old_image CAPABILITY=events-v1 PODS_MODE=verify verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY= PODS_MODE=verify verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify CURRENT_POD_READY=false verify; then exit 1; fi
if CURRENT_IMAGE=$new_image CAPABILITY=events-v1 PODS_MODE=verify POD_DELETE_READY=false verify; then exit 1; fi
if CURRENT_IMAGE=$old_image CAPABILITY= PODS_MODE=legacy POD_DELETE_READY=false prepare; then exit 1; fi

python3 - "$root/.helm/values.ai-forge.agent.yaml" <<'PYTHON'
import sys, yaml
values = yaml.safe_load(open(sys.argv[1], encoding='utf-8'))
assert values['podAnnotations'] == {'ai-forge/status-writer': 'events-v1'}
PYTHON

printf 'Agent rollout tests passed\n'
