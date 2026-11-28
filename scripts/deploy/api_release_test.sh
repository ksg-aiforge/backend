#!/usr/bin/env bash

set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
script="$root/scripts/deploy/api_release.sh"
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT

export PATH="$fixture/bin:$PATH"
export API_RELEASE_TEST_FIXTURE="$fixture"
export NAMESPACE=ai-forge CI_DEFAULT_BRANCH=main DOCKER_TAG=01234567
export CI_COMMIT_SHA=0123456789abcdef0123456789abcdef01234567
export API_CONFIG_NAME=ai-forge-api-config-0123456789ab-0123456789abcdef01234567
export PLATFORM_CONFIG_NAME=ai-forge-agent-config-0123456789abcdef01234567
export API_CHART="$fixture/chart" API_VALUES_FILE="$fixture/values.yaml" HELM_TIMEOUT=5m
export CHART_VERSION_SELECTEL=0.1.7
repo=registry.example.invalid/limits-registry/ai-forge-backend
digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
mkdir -p "$fixture/bin" "$API_CHART"
printf '{}\n' >"$API_VALUES_FILE"
printf '%s\n' "$repo" >"$fixture/catalog-image-repository.txt"
printf '{"containerimage.digest":"%s"}\n' "$digest" >"$fixture/catalog-image.json"

cat >"$fixture/bin/git" <<'MOCK'
#!/usr/bin/env bash
printf '%s\trefs/heads/main\n' "${REMOTE_SHA:-$CI_COMMIT_SHA}"
MOCK
cat >"$fixture/bin/helm" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$API_RELEASE_TEST_FIXTURE/helm.calls"
[[ $1 == upgrade && $2 == --install ]]
MOCK
cat >"$fixture/bin/kubectl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2" == '--namespace ai-forge' ]]
shift 2
for arg in "$@"; do
  [[ $arg != --request-timeout* ]] || exit 1
done
printf '%s\n' "$*" >>"$API_RELEASE_TEST_FIXTURE/kubectl.calls"
case "$1 $2" in
  'rollout status')
    [[ ${WORKLOAD_AVAILABLE:-true} == true ]]
    ;;
  'get deployment')
    jq -n \
      --arg image "${LIVE_IMAGE:-registry.example.invalid/limits-registry/ai-forge-backend:01234567}" \
      --arg config "${LIVE_CONFIG:-$API_CONFIG_NAME}" \
      --arg shared "${LIVE_SHARED_CONFIG:-$PLATFORM_CONFIG_NAME}" \
      --argjson available "${AVAILABLE_REPLICAS:-1}" \
      '{metadata:{uid:"deployment-uid",annotations:{"deployment.kubernetes.io/revision":"7"}},
        spec:{replicas:1,template:{spec:{containers:[{name:"ai-forge-api",image:$image}],
        volumes:[{name:"config",configMap:{name:$config}},{name:"shared-config",configMap:{name:$shared}}]}}},
        status:{availableReplicas:$available}}'
    ;;
  'get replicasets')
    jq -n \
      --arg image "${LIVE_IMAGE:-registry.example.invalid/limits-registry/ai-forge-backend:01234567}" \
      '{items:[
        {metadata:{name:"ai-forge-api-current",uid:"current-rs",annotations:{"deployment.kubernetes.io/revision":"7"},
          ownerReferences:[{kind:"Deployment",name:"ai-forge-api",uid:"deployment-uid",controller:true}]},
          spec:{replicas:1,template:{spec:{containers:[{name:"ai-forge-api",image:$image}]} }},status:{readyReplicas:1}},
        {metadata:{name:"ai-forge-api-old",uid:"old-rs",annotations:{"deployment.kubernetes.io/revision":"6"},
          ownerReferences:[{kind:"Deployment",name:"ai-forge-api",uid:"deployment-uid",controller:true}]},
          spec:{replicas:0,template:{spec:{containers:[{name:"ai-forge-api",image:"old"}]}}},status:{readyReplicas:0}}
      ]}'
    ;;
  'get pods')
    jq -n \
      --arg image "${LIVE_IMAGE:-registry.example.invalid/limits-registry/ai-forge-backend:01234567}" \
      --arg imageID "${CURRENT_IMAGE_ID:-registry.example.invalid/limits-registry/ai-forge-backend@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef}" \
      '{items:[
        {metadata:{name:"current-pod",ownerReferences:[{kind:"ReplicaSet",name:"ai-forge-api-current",uid:"current-rs",controller:true}]},
          status:{phase:"Running",conditions:[{type:"Ready",status:"True"}],
            containerStatuses:[{name:"ai-forge-api",image:$image,imageID:$imageID,ready:true}]}},
        {metadata:{name:"old-pod",ownerReferences:[{kind:"ReplicaSet",name:"ai-forge-api-old",uid:"old-rs",controller:true}]},
          status:{phase:"Running",conditions:[{type:"Ready",status:"True"}],
            containerStatuses:[{name:"ai-forge-api",image:"old",imageID:"old@sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",ready:true}]}}
      ]}'
    ;;
  'get service')
    if [[ ${SERVICE_AVAILABLE:-true} == true ]]; then
      printf '%s\n' '{"spec":{"ports":[{"name":"http","port":8080,"targetPort":"http"},{"name":"health","port":8081,"targetPort":"health"},{"name":"metrics","port":9090,"targetPort":"metrics"}]}}'
    else
      exit 1
    fi
    ;;
  'get ingress')
    jq -n \
      --arg host "${LIVE_HOST:-api.softline.ksg.rocks}" \
      --arg secret "${LIVE_TLS:-api-softline-ksg-rocks-tls}" \
      --arg issuer "${LIVE_ISSUER:-letsencrypt-prod}" \
      '{metadata:{annotations:{"cert-manager.io/cluster-issuer":$issuer}},
        spec:{tls:[{hosts:[$host],secretName:$secret}],rules:[{host:$host,http:{paths:[{backend:{service:{name:"ai-forge-api",port:{number:8080}}}}]}}]}}'
    ;;
  *)
    printf 'unexpected kubectl arguments: %s\n' "$*" >&2
    exit 1
    ;;
esac
MOCK
cat >"$fixture/bin/wget" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ "$*" == "-qO- http://ai-forge-api.ai-forge.svc.cluster.local:8081/health/ready" ]]
printf '%s\n' "$*" >>"$API_RELEASE_TEST_FIXTURE/wget.calls"
[[ ${HEALTH_READY:-true} != false ]] || exit 1
if [[ ${HEALTH_READY:-true} == retry ]]; then
  [[ $(wc -l <"$API_RELEASE_TEST_FIXTURE/wget.calls") == 2 ]] || exit 1
fi
printf '%s\n' "${HEALTH_BODY:-ok}"
MOCK
cat >"$fixture/bin/timeout" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1 $2" == "10 wget" ]]
printf '%s\n' "$*" >>"$API_RELEASE_TEST_FIXTURE/timeout.calls"
shift
exec "$@"
MOCK
cat >"$fixture/bin/sleep" <<'MOCK'
#!/usr/bin/env bash
[[ $1 == 10 ]]
MOCK
chmod +x "$fixture/bin/git" "$fixture/bin/helm" "$fixture/bin/kubectl" "$fixture/bin/sleep" "$fixture/bin/timeout" "$fixture/bin/wget"

run() { (cd -- "$fixture" && bash "$script"); }
no_helm_call() { [[ ! -s "$fixture/helm.calls" ]]; }
reset_calls() { : >"$fixture/helm.calls"; : >"$fixture/kubectl.calls"; : >"$fixture/wget.calls"; }

reset_calls
run
grep -Fq "upgrade --install ai-forge-api $API_CHART" "$fixture/helm.calls"
grep -Fq -- "--set-string image.repository=$repo" "$fixture/helm.calls"
grep -Fq -- "--set-string image.tag=$DOCKER_TAG" "$fixture/helm.calls"
if grep -Fq -- "--set-string image.tag=$DOCKER_TAG@" "$fixture/helm.calls"; then exit 1; fi
grep -Fq -- "--set-string volumes[0].configMap.name=$API_CONFIG_NAME" "$fixture/helm.calls"
grep -Fq -- "--set-string volumes[2].configMap.name=$PLATFORM_CONFIG_NAME" "$fixture/helm.calls"
grep -Fqx 'rollout status deployment/ai-forge-api --timeout=5m' "$fixture/kubectl.calls"
grep -Fqx '10 wget -qO- http://ai-forge-api.ai-forge.svc.cluster.local:8081/health/ready' "$fixture/timeout.calls"

reset_calls
if PLATFORM_CONFIG_NAME= run; then exit 1; fi
no_helm_call

reset_calls
if REMOTE_SHA=ffffffffffffffffffffffffffffffffffffffff run; then exit 1; fi
no_helm_call

reset_calls
printf '{"containerimage.digest":"sha256:bad"}\n' >"$fixture/catalog-image.json"
if run; then exit 1; fi
no_helm_call
printf '{"containerimage.digest":"%s"}\n' "$digest" >"$fixture/catalog-image.json"

reset_calls
if LIVE_IMAGE="$repo:old" run; then exit 1; fi
if LIVE_CONFIG=ai-forge-api-config-0123456789ab-ffffffffffffffffffffffff run; then exit 1; fi
if LIVE_SHARED_CONFIG=ai-forge-agent-config-ffffffffffffffffffffffff run; then exit 1; fi
if WORKLOAD_AVAILABLE=false run; then exit 1; fi
if AVAILABLE_REPLICAS=0 run; then exit 1; fi
if CURRENT_IMAGE_ID="$repo@sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff" run; then exit 1; fi
if SERVICE_AVAILABLE=false run; then exit 1; fi
if LIVE_HOST=wrong.example.invalid run; then exit 1; fi
if LIVE_ISSUER=wrong-issuer run; then exit 1; fi
if HEALTH_READY=false run; then exit 1; fi
if HEALTH_BODY=unexpected run; then exit 1; fi

reset_calls
HEALTH_READY=retry run
[[ $(wc -l <"$fixture/wget.calls") == 2 ]]

python3 - "$root/.gitlab-ci.yml" <<'PYTHON'
import sys
from pathlib import Path

import yaml

pipeline = yaml.safe_load(Path(sys.argv[1]).read_text())
config = pipeline['config_api']
deploy = pipeline['deploy_api']
assert config['stage'] == 'config'
assert 'api_config.sh publish "$HELM_VALUES_FILE"' in '\n'.join(config['script'])
assert config['artifacts']['reports']['dotenv'] == 'api-config.env'
assert deploy['stage'] == 'deploy'
assert deploy['resource_group'] == 'ai-forge-api'
assert deploy['environment']['name'] == 'ai-forge/api'
assert deploy['variables']['API_VALUES_FILE'] == '.helm/values.ai-forge.api.yaml'
assert deploy['variables']['API_CHART'].endswith('/limits-chart')
assert deploy['needs'] == [
    {'job': 'build_selectel', 'artifacts': True},
    {'job': 'config_api', 'artifacts': True},
    {'job': 'config_selectel', 'artifacts': True},
    {'job': 'deploy_selectel', 'artifacts': False},
]
agent_deploy = pipeline['deploy_selectel']
agent_script = '\n'.join(agent_deploy['script'])
prepare = 'agent_rollout.sh prepare'
complete = 'agent_rollout.sh verify "$agent_image"'
upgrade = 'helm upgrade --install "$PROJECT_NAME"'
assert 'kubectl --namespace "$NAMESPACE" patch deployment "$PROJECT_NAME"' in agent_script
restore = '--type=merge --patch \'{"spec":{"replicas":1}}\''
reconcile = 'agent_rollout.sh reconcile "$writer_pod"'
assert agent_script.index(prepare) < agent_script.index(upgrade) < agent_script.index(restore) < agent_script.index(complete) < agent_script.index(reconcile)
assert 'api_release.sh' in '\n'.join(deploy['script'])
PYTHON

printf 'API release tests passed\n'
