#!/usr/bin/env bash
set -euo pipefail

readonly import_job=ai-forge-catalog-import legacy=ai-forge-catalog
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
readonly root

die() { printf '%s\n' "$*" >&2; exit 1; }
# Client config overrides such as --request-timeout prevent in-cluster fallback.
kube() { kubectl --namespace "$NAMESPACE" "$@"; }

check_revision() {
  local live
  live=$(git ls-remote --exit-code origin "refs/heads/${CI_DEFAULT_BRANCH:?}" 2>/dev/null) ||
    die 'Cannot verify the current default-branch revision'
  [[ ${live%%$'\t'*} == "$CI_COMMIT_SHA" ]] || die 'This pipeline has been superseded by a newer default-branch revision'
}

check_legacy() {
  local deployment replicasets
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

render_job() (
  local operation=$1 name=$2 deadline=$3 ttl=$4
  shift 4
  local repository digest
  [[ ${CI_COMMIT_SHA:-} =~ ^[0-9a-f]{40}$ && ${CI_PIPELINE_ID:-} =~ ^[0-9]+$ ]] || die 'Missing pipeline identity'
  [[ ${PLATFORM_CONFIG_NAME:-} =~ ^ai-forge-agent-config-[0-9a-f]{24}$ ]] || die 'Missing versioned ConfigMap artifact'
  [[ -s catalog-image-repository.txt && -s catalog-image.json ]] || die 'Missing image build artifacts'
  repository=$(<catalog-image-repository.txt)
  digest=$(jq -er '."containerimage.digest" | strings' catalog-image.json)
  [[ $repository =~ ^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+$ && $digest =~ ^sha256:[0-9a-f]{64}$ ]] ||
    die 'Invalid image build artifacts'

  export CATALOG_JOB_NAME="$name" CATALOG_OPERATION="$operation" CATALOG_DEADLINE="$deadline" CATALOG_TTL="$ttl"
  export CATALOG_IMAGE="$repository@$digest"
  CATALOG_ARGS=$(jq -cn '$ARGS.positional' --args -- catalog "$operation" --config /opt/ai-forge/agent.yaml "$@")
  export CATALOG_ARGS
  local template="$root/.helm/catalog-job.yaml"
  if [[ $operation == search-index ]]; then template="$root/.helm/catalog-search-index-job.yaml"; fi
  envsubst '$CATALOG_JOB_NAME $CATALOG_OPERATION $CATALOG_DEADLINE $CATALOG_TTL $CATALOG_IMAGE $CATALOG_ARGS
    $CI_COMMIT_SHA $CI_PIPELINE_ID $PLATFORM_CONFIG_NAME' < "$template"
)

publish_import_template() {
  local job
  job=$(render_job import "$import_job" 172800 86400 \
    --seed auto --rps 4 --workers 16 --max-failure-ratio 0.5 --failure-pause 10m \
    --priority-vendors astralinux,contentai,kripto-pro,cyberprotect,drweb,kaspersky,pro32,yandex,basealt,positive-technologies,redsoft,usergate)
  check_revision
  check_legacy
  {
    cat <<EOF
apiVersion: batch/v1
kind: CronJob
metadata:
  name: $import_job
spec:
  schedule: "0 0 * * *"
  suspend: true
  concurrencyPolicy: Forbid
  successfulJobsHistoryLimit: 1
  failedJobsHistoryLimit: 1
  jobTemplate:
EOF
    # A JobTemplateSpec takes the Job's metadata and spec. The operator supplies the Job name.
    sed -n '/^metadata:$/,$p' <<< "$job" | sed '/^  name: /d; s/^/    /'
  } | kube apply -f -
}

job_uid() { jq -er '.metadata.uid | strings | select(test("^[a-z0-9-]+$"))'; }

logs_for_uid() {
  local uid=$1 pods pod result=0
  pods=$(kube get pods -l "batch.kubernetes.io/controller-uid=$uid" -o json | jq -r --arg uid "$uid" '
    .items[] | select(any(.metadata.ownerReferences[]?; .kind == "Job" and .uid == $uid and .controller))
    | .metadata.name') || return 1
  if [[ -z $pods ]]; then
    printf 'No pods remain for Job UID %s\n' "$uid" >&2
    return 1
  fi
  while IFS= read -r pod; do
    printf 'Pod %s\n' "$pod"
    kube logs "$pod" -c catalog --tail=200 || result=1
  done <<< "$pods"
  return "$result"
}

wait_job() {
  local name=$1 uid=$2 end=$((SECONDS + $3)) job state
  while (( SECONDS < end )); do
    job=$(kube get job "$name" -o json)
    [[ $(job_uid <<< "$job") == "$uid" ]] || die "Job $name was replaced while waiting"
    state=$(jq -r '.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))
      | .type' <<< "$job")
    case $state in
      Complete|Failed)
        printf 'Job %s: %s\n' "$name" "$state"
        logs_for_uid "$uid" || printf 'Logs were unavailable for Job %s\n' "$name" >&2
        [[ $state == Complete ]] || die "Job $name failed"
        return
        ;;
    esac
    sleep 2
  done
  logs_for_uid "$uid" || :
  die "Timed out waiting for Job $name"
}

[[ ${NAMESPACE:-} == ai-forge ]] || die 'Catalog Jobs require namespace ai-forge'

operation=${1:-}
case $operation in
  publish-template)
    publish_import_template
    exit
    ;;
  status)
    [[ ${CI_JOB_ID:-} =~ ^[0-9]+$ ]] || die 'Missing CI job ID'
    name=ai-forge-catalog-status-$CI_JOB_ID deadline=300 ttl=300
    args=()
    ;;
  feed)
    name=ai-forge-catalog-feed deadline=1800 ttl=300
    args=()
    if [[ ${CATALOG_FEED_PUBLISH_LATEST:-false} == true ]]; then
      args+=(--publish-latest)
    fi
    ;;
  search-index)
    kube get deployment ai-forge-agent -o json | jq -e --arg config "$PLATFORM_CONFIG_NAME" '
      .status.observedGeneration == .metadata.generation and
      .status.updatedReplicas == .spec.replicas and
      .status.replicas == .spec.replicas and
      any(.spec.template.spec.volumes[]; .name == "config" and .configMap.name == $config)
    ' >/dev/null || die 'Agent rollout or mounted configuration does not match this release'
    check_revision
    check_legacy
    kube get jobs -l app.kubernetes.io/component=import -o json | jq -e '
      all(.items[]; any(.status.conditions[]?; .status == "True" and (.type == "Complete" or .type == "Failed")))
    ' >/dev/null || die 'Finish the catalog import before indexing'
    name=ai-forge-catalog-search-index deadline=10900 ttl=300
    args=()
    ;;
  logs)
    job=$(kube get job "$import_job" -o json)
    jq '{active: .status.active, succeeded: .status.succeeded, failed: .status.failed,
      conditions: [.status.conditions[]? | {type, status, reason, lastTransitionTime}]}' <<< "$job"
    logs_for_uid "$(job_uid <<< "$job")"
    exit
    ;;
  *) die 'Usage: catalog_job.sh publish-template|status|feed|search-index|logs';;
esac

manifest=$(render_job "$operation" "$name" "$deadline" "$ttl" "${args[@]}")
job=$(kube create -f - -o json <<< "$manifest")
uid=$(job_uid <<< "$job")
printf 'Created Job %s (UID %s)\n' "$name" "$uid"
wait_job "$name" "$uid" "$((deadline + 30))"
