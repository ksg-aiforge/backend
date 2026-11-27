#!/usr/bin/env bash
set -euo pipefail

script=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/catalog_job.sh
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT

export PATH="$fixture:$PATH"
export CATALOG_TEST_FIXTURE="$fixture"
export NAMESPACE=ai-forge CI_DEFAULT_BRANCH=main CI_PIPELINE_ID=17 CI_JOB_ID=42 DOCKER_TAG=01234567
export CI_COMMIT_SHA=0123456789012345678901234567890123456789
export PLATFORM_CONFIG_NAME=ai-forge-agent-config-012345678901234567890123
repo=registry.example.org/limits-registry/ai-forge-backend
digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
printf '%s\n' "$repo" > "$fixture/catalog-image-repository.txt"
printf '{"containerimage.digest":"%s"}\n' "$digest" > "$fixture/catalog-image.json"

cat > "$fixture/git" <<'MOCK'
#!/usr/bin/env bash
printf '%s\trefs/heads/main\n' "${REMOTE_SHA:-$CI_COMMIT_SHA}"
MOCK
cat > "$fixture/kubectl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2" == '--namespace ai-forge' ]]
shift 2
if [[ $1 == --request-timeout=* ]]; then
  printf '%s\n' 'kubectl must preserve in-cluster configuration' >&2
  exit 1
fi
cd -- "$CATALOG_TEST_FIXTURE"
printf '%s\n' "$*" >> calls
case "$1 $2" in
  'get statefulset')
    jq -n --argjson ready "${MEILI_READY:-1}" '{metadata:{generation:1},spec:{replicas:1},
      status:{observedGeneration:1,readyReplicas:$ready,updatedReplicas:1}}'
    ;;
  'get deployment')
    if [[ $3 == ai-forge-agent ]]; then
      jq -n --arg config "${AGENT_TEST_CONFIG:-$PLATFORM_CONFIG_NAME}" --arg image "backend:${AGENT_TAG:-$DOCKER_TAG}" '{metadata:{generation:1},
        spec:{replicas:1,template:{spec:{containers:[{args:["agent"],image:$image}],volumes:[{name:"config",configMap:{name:$config}}]}}},
        status:{observedGeneration:1,replicas:1,updatedReplicas:1}}'
      exit
    fi
    if [[ ${LEGACY_MODE:-} == active ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"observedGeneration":2,"replicas":1}}'
    elif [[ ${LEGACY_MODE:-} == stale ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":0},"status":{"observedGeneration":1}}'
    elif [[ ${LEGACY_MODE:-} == stopped || ${LEGACY_MODE:-} == custom ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":0},"status":{"observedGeneration":2}}'
    fi
    ;;
  'get jobs')
    if [[ ${IMPORT_TEST_STATE:-} == active ]]; then
      printf '%s\n' '{"items":[{"status":{"active":1}}]}'
    else
      printf '%s\n' '{"items":[]}'
    fi
    ;;
  'get replicasets')
    printf '%s\n' '{"items":[{"metadata":{"uid":"old-rs","ownerReferences":[{"kind":"Deployment","name":"ai-forge-catalog","controller":true}]}}]}'
    ;;
  'get pods')
    if [[ $* == *batch.kubernetes.io/controller-uid* ]]; then
      printf '%s\n' '{"items":[{"metadata":{"name":"run-pod","ownerReferences":[{"kind":"Job","uid":"test-uid","controller":true}]}}]}'
    elif [[ ${LEGACY_MODE:-} == orphan ]]; then
      printf '%s\n' '{"items":[{"metadata":{"name":"old-pod","labels":{"app.kubernetes.io/instance":"ai-forge-catalog","app.kubernetes.io/name":"ai-forge-catalog"}},"status":{"phase":"Running"}}]}'
    elif [[ ${LEGACY_MODE:-} == custom && $* != *app.kubernetes.io/instance* ]]; then
      printf '%s\n' '{"items":[{"metadata":{"name":"old-pod","ownerReferences":[{"kind":"ReplicaSet","name":"custom-chart-pod","uid":"old-rs","controller":true}]},"status":{"phase":"Running"}}]}'
    else
      printf '%s\n' '{"items":[]}'
    fi
    ;;
  'apply -f')
    cat > manifest
    printf '%s\n' 'cronjob configured'
    ;;
  'create -f')
    cat > manifest
    if [[ ${CREATE_MODE:-} == duplicate ]]; then
      printf '%s\n' 'Error from server (AlreadyExists)' >&2
      exit 1
    fi
    printf '%s\n' '{"metadata":{"uid":"test-uid"}}'
    ;;
  'get job')
    printf '{"metadata":{"uid":"test-uid"},"status":{"conditions":[{"type":"%s","status":"True"}]}}\n' \
      "${JOB_STATE:-Complete}"
    ;;
  'logs run-pod')
    if [[ ${LOG_MODE:-} == missing ]]; then exit 1; fi
    printf '%s\n' 'catalog report'
    ;;
  *) printf 'Unexpected kubectl arguments: %s\n' "$*" >&2; exit 1;;
esac
MOCK
chmod +x "$fixture/git" "$fixture/kubectl"

run() { (cd -- "$fixture" && bash "$script" "$@"); }
absent() {
  if grep -Eq -- "$1" "$2"; then
    printf 'Unexpected %s in %s\n' "$1" "$2" >&2
    return 1
  fi
}

run publish-template
grep -Fqx 'kind: CronJob' "$fixture/manifest"
grep -Fq 'name: ai-forge-catalog-import' "$fixture/manifest"
grep -Fqx '  suspend: true' "$fixture/manifest"
grep -Fqx '  jobTemplate:' "$fixture/manifest"
grep -Fqx '    spec:' "$fixture/manifest"
grep -Fq "image: $repo@$digest" "$fixture/manifest"
grep -Fq "name: $PLATFORM_CONFIG_NAME" "$fixture/manifest"
grep -Fq '"--seed","auto"' "$fixture/manifest"
grep -Fq 'activeDeadlineSeconds: 172800' "$fixture/manifest"
absent --seed-limit "$fixture/manifest"
LEGACY_MODE=stopped run publish-template
absent '^(create|delete|replace|patch) ' "$fixture/calls"

for mode in active stale orphan custom; do
  : > "$fixture/calls"
  if LEGACY_MODE=$mode run publish-template; then exit 1; fi
  absent '^(apply|create) ' "$fixture/calls"
done

: > "$fixture/calls"
if REMOTE_SHA=stale run publish-template; then exit 1; fi
[[ ! -s $fixture/calls ]]
if PLATFORM_CONFIG_NAME= run publish-template; then exit 1; fi
[[ ! -s $fixture/calls ]]
if run import; then exit 1; fi
[[ ! -s $fixture/calls ]]

REMOTE_SHA=stale run status | grep -Fq 'catalog report'
grep -Fq 'name: ai-forge-catalog-status-42' "$fixture/manifest"
absent --publish-latest "$fixture/manifest"
REMOTE_SHA=stale run feed
grep -Fq 'name: ai-forge-catalog-feed' "$fixture/manifest"
absent --publish-latest "$fixture/manifest"
if CREATE_MODE=duplicate run feed; then exit 1; fi
if JOB_STATE=Failed CATALOG_FEED_PUBLISH_LATEST=true run feed; then exit 1; fi
grep -Fq '"--publish-latest"' "$fixture/manifest"
output=$(LOG_MODE=missing run status)
grep -Fq 'Complete' <<< "$output"
run logs | grep -Fq 'catalog report'

: > "$fixture/calls"
if AGENT_TEST_CONFIG=stale run search-index; then exit 1; fi
absent '^create ' "$fixture/calls"
if IMPORT_TEST_STATE=active run search-index; then exit 1; fi
absent '^create ' "$fixture/calls"
run search-index
grep -Fq 'secretName: ai-forge-matching-indexer' "$fixture/manifest"
grep -Fq '"catalog","search-index","--config","/opt/ai-forge/agent.yaml"' "$fixture/manifest"
grep -Fq "image: $repo@$digest" "$fixture/manifest"


: > "$fixture/calls"
IMPORT_TEST_STATE=active run publish-index-template
grep -Fqx '  name: ai-forge-catalog-search-index' "$fixture/manifest"
grep -Fqx '  suspend: true' "$fixture/manifest"
absent '^create ' "$fixture/calls"
python3 - "$fixture/manifest" "$fixture/check-index" <<'PYTHON'
import sys, yaml
from pathlib import Path
cron = yaml.safe_load(Path(sys.argv[1]).read_text())
assert cron['kind'] == 'CronJob' and cron['spec']['concurrencyPolicy'] == 'Forbid'
job = cron['spec']['jobTemplate']
assert 'name' not in job['metadata']
assert job['spec']['backoffLimit'] == 0 and job['spec']['activeDeadlineSeconds'] == 10900
pod = job['spec']['template']['spec']
indexer, = pod['containers']
guard, = pod['initContainers']
assert indexer['args'] == ['catalog','search-index','--config','/opt/ai-forge/agent.yaml']
assert pod['automountServiceAccountToken'] is False
assert [m['name'] for m in guard['volumeMounts']] == ['cluster-read']
assert 'cluster-read' not in {m['name'] for m in indexer['volumeMounts']}
assert 'sha256:' in indexer['image'] and pod['serviceAccountName'] == 'ai-forge-index-preflight'
Path(sys.argv[2]).write_text(guard['args'][0])
PYTHON
(cd "$fixture" && bash "$fixture/check-index")
if (cd "$fixture" && IMPORT_TEST_STATE=active bash "$fixture/check-index"); then exit 1; fi
if (cd "$fixture" && AGENT_TEST_CONFIG=stale bash "$fixture/check-index"); then exit 1; fi
: > "$fixture/calls"
if REMOTE_SHA=stale run publish-index-template; then exit 1; fi
absent '^(apply|create) ' "$fixture/calls"
if (cd "$fixture" && AGENT_TAG=old bash "$fixture/check-index"); then exit 1; fi
if (cd "$fixture" && MEILI_READY=0 bash "$fixture/check-index"); then exit 1; fi
printf 'Catalog Job delivery tests passed\n'
