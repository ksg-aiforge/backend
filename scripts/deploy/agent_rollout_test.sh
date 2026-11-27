#!/usr/bin/env bash

set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
export PATH="$fixture/bin:$PATH" AGENT_ROLLOUT_TEST_FIXTURE="$fixture"
export NAMESPACE=ai-forge PROJECT_NAME=ai-forge-agent HELM_TIMEOUT=5m
mkdir -p "$fixture/bin"

cat >"$fixture/bin/kubectl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$AGENT_ROLLOUT_TEST_FIXTURE/calls"
[[ "$1 $2" == '--namespace ai-forge' ]]
shift 2
case "$1 $2" in
  'rollout status') [[ ${ROLLOUT_READY:-true} == true ]];;
  'get deployment')
    if [[ $* == *jsonpath=*uid* ]]; then printf 'deployment-uid'; else printf '9'; fi
    ;;
  'get replicasets')
    if [[ ${CURRENT_RS:-true} == true ]]; then
      printf '%s\n' '{"items":[{"metadata":{"ownerReferences":[{"kind":"Deployment","uid":"deployment-uid","controller":true}],"annotations":{"deployment.kubernetes.io/revision":"9"},"labels":{"pod-template-hash":"current-hash"}}}]}'
    else
      printf '%s\n' '{"items":[]}'
    fi
    ;;
  'get pods') printf '%s\n' 'pod/old-agent';;
  'wait --for=delete') [[ ${OLD_POD_TERMINATED:-true} == true ]];;
  *) exit 1;;
esac
MOCK
chmod +x "$fixture/bin/kubectl"

run() { bash "$root/scripts/deploy/agent_rollout.sh"; }

: >"$fixture/calls"
run
grep -Fqx -- '--namespace ai-forge rollout status deployment/ai-forge-agent --timeout=5m' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge get pods -l app.kubernetes.io/instance=ai-forge-agent,pod-template-hash!=current-hash -o name' "$fixture/calls"
grep -Fqx -- '--namespace ai-forge wait --for=delete pod/old-agent --timeout=5m' "$fixture/calls"

if ROLLOUT_READY=false run; then exit 1; fi
if CURRENT_RS=false run; then exit 1; fi
if OLD_POD_TERMINATED=false run; then exit 1; fi

printf 'Agent rollout tests passed\n'
