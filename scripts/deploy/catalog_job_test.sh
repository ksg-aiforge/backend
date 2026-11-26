#!/usr/bin/env bash
set -euo pipefail

script=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/catalog_job.sh
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT

export PATH="$fixture:$PATH"
export CATALOG_TEST_FIXTURE="$fixture"
export NAMESPACE=ai-forge CI_DEFAULT_BRANCH=main CI_PIPELINE_ID=17 CI_JOB_ID=42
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
[[ "$1 $2" == '--namespace ai-forge' && $3 == --request-timeout=* ]]
shift 3
cd -- "$CATALOG_TEST_FIXTURE"
printf '%s\n' "$*" >> calls
case "$1 $2" in
  'get deployment')
    if [[ ${LEGACY_MODE:-} == active ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"observedGeneration":2,"replicas":1}}'
    elif [[ ${LEGACY_MODE:-} == stale ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":0},"status":{"observedGeneration":1}}'
    elif [[ ${LEGACY_MODE:-} == stopped || ${LEGACY_MODE:-} == custom ]]; then
      printf '%s\n' '{"metadata":{"generation":2},"spec":{"replicas":0},"status":{"observedGeneration":2}}'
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
    printf '%s\n' 'cronjob.batch/ai-forge-catalog-import configured'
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

mv "$fixture/kubectl" "$fixture/connected-kubectl"
printf '#!/bin/sh\nprintf "no Kubernetes connection in child shell\\n" >&2\nexit 1\n' > "$fixture/kubectl"
chmod +x "$fixture/kubectl"
if run publish-template; then exit 1; fi
(
  cd -- "$fixture"
  kubectl() { "$fixture/connected-kubectl" "$@"; }
  source "$script"
  publish_import_template
  catalog_job status
  catalog_job feed
  catalog_job logs
)

printf '%s\n' 'Catalog Job delivery tests passed'
