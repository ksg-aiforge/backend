#!/usr/bin/env bash

set -euo pipefail

chart=${LIMITS_CHART_PACKAGE:?Set LIMITS_CHART_PACKAGE to limits-chart 0.1.7}
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
values="$root/.helm/values.ai-forge.api.yaml"
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
config=ai-forge-api-config-0123456789ab-0123456789abcdef01234567
shared=ai-forge-agent-config-0123456789abcdef01234567

[[ $(helm show chart "$chart" | awk '$1 == "version:" {print $2}') == 0.1.7 ]]

render() {
  helm template ai-forge-api "$chart" \
    --namespace ai-forge \
    --values "$values" \
    --set-string image.repository=registry.example.invalid/ai-forge-backend \
    --set-string image.tag=01234567 \
    --set-string "volumes[0].configMap.name=$config" \
    --set-string "volumes[2].configMap.name=$shared" \
    "$@"
}

verify_service() {
  local manifest=$1
  grep -Fqx 'kind: Service' "$manifest" &&
    grep -Fqx '    - port: 8080' "$manifest" &&
    grep -Fqx '      targetPort: http' "$manifest" &&
    grep -Fqx '    - name: health' "$manifest" &&
    grep -Fqx '      port: 8081' "$manifest" &&
    grep -Fqx '    - name: metrics' "$manifest" &&
    grep -Fqx '      port: 9090' "$manifest"
}

render >"$fixture/all.yaml"
python3 - "$fixture/all.yaml" <<'PYTHON'
import re
import sys

import yaml

label = re.compile(r"^(([A-Za-z0-9][-A-Za-z0-9_.]{0,61})?[A-Za-z0-9])?$")

def validate(node, path="document"):
    if isinstance(node, dict):
        for key, value in node.items():
            child = f"{path}.{key}"
            if key in {"labels", "matchLabels"} and isinstance(value, dict):
                for name, item in value.items():
                    assert isinstance(item, str), f"{child}.{name} is not a string"
                    assert len(item) <= 63, f"{child}.{name} exceeds 63 characters: {item}"
                    assert label.fullmatch(item), f"{child}.{name} is invalid: {item}"
            validate(value, child)
    elif isinstance(node, list):
        for index, value in enumerate(node):
            validate(value, f"{path}[{index}]")

for index, document in enumerate(yaml.safe_load_all(open(sys.argv[1], encoding="utf-8"))):
    validate(document, f"document[{index}]")
    if document and document.get("kind") == "Deployment":
        pod = document["spec"]["template"]["spec"]
        container = next(item for item in pod["containers"] if item["name"] == "ai-forge-api")
        volume = next(item for item in pod["volumes"] if item["name"] == "shared-config")
        assert volume["configMap"]["name"] == "ai-forge-agent-config-0123456789abcdef01234567"
        assert volume["configMap"]["items"] == [{"key": "agent.yaml", "path": "agent.yaml"}]
        mount = next(item for item in container["volumeMounts"] if item["name"] == volume["name"])
        assert mount["mountPath"] == "/opt/ai-forge/shared" and mount["readOnly"] is True
        assert container["args"][-2:] == ["--s3-config", "/opt/ai-forge/shared/agent.yaml"]
        assert container["imagePullPolicy"] == "Always"
PYTHON
[[ $(grep -c '^kind: Deployment$' "$fixture/all.yaml") == 1 ]]
[[ $(grep -c '^kind: Service$' "$fixture/all.yaml") == 1 ]]
[[ $(grep -c '^kind: Ingress$' "$fixture/all.yaml") == 1 ]]
[[ $(grep -c '^kind: Job$' "$fixture/all.yaml" || true) == 0 ]]
grep -Fqx '          command:' "$fixture/all.yaml"
grep -Fqx '            - ai-forge' "$fixture/all.yaml"
grep -Fqx '            - api' "$fixture/all.yaml"
grep -Fqx '            - /opt/ai-forge/api.yaml' "$fixture/all.yaml"
grep -Fqx '          image: "registry.example.invalid/ai-forge-backend:01234567"' "$fixture/all.yaml"
grep -Fqx '        - name: craas-auth' "$fixture/all.yaml"
grep -Fqx '              containerPort: 8080' "$fixture/all.yaml"
grep -Fqx '              containerPort: 8081' "$fixture/all.yaml"
grep -Fqx '              containerPort: 9090' "$fixture/all.yaml"
grep -Fqx '            runAsNonRoot: true' "$fixture/all.yaml"
grep -Fqx '            readOnlyRootFilesystem: true' "$fixture/all.yaml"
grep -Fqx '            allowPrivilegeEscalation: false' "$fixture/all.yaml"
grep -Fqx '              - ALL' "$fixture/all.yaml"
grep -Fqx "            name: $config" "$fixture/all.yaml"
grep -Fqx '                name: ai-forge-cockroachdb-client' "$fixture/all.yaml"
grep -Fqx '                name: cockroachdb-node-secret' "$fixture/all.yaml"
if grep -Fq 'ai-forge-matching-agent' "$fixture/all.yaml"; then
  echo 'agent-only matching Secret leaked into API release' >&2
  exit 1
fi
grep -Fqx '    cert-manager.io/cluster-issuer: letsencrypt-prod' "$fixture/all.yaml"
grep -Fqx '    - host: "api.softline.ksg.rocks"' "$fixture/all.yaml"
grep -Fqx '      secretName: api-softline-ksg-rocks-tls' "$fixture/all.yaml"

render --show-only templates/service.yaml >"$fixture/service.yaml"
verify_service "$fixture/service.yaml"
render --show-only templates/service.yaml --set service.port=8081 >"$fixture/bad-service.yaml"
if verify_service "$fixture/bad-service.yaml"; then
  echo 'wrong API Service port passed release validation' >&2
  exit 1
fi

render \
  --set-string hookJob[0].name=forbidden-api-init \
  --set-string hookJob[0].hook=pre-install \
  --set-string hookJob[0].hook_weight=-5 \
  --set-string hookJob[0].hook_delete_policy=before-hook-creation \
  --set-string hookJob[0].cmd=true \
  --set hookJob[0].securityContext.enabled=false \
  --set hookJob[0].resources.requests.memory=16Mi >"$fixture/with-hook.yaml"
if ! grep -Fqx 'kind: Job' "$fixture/with-hook.yaml"; then
  echo 'negative migration hook fixture did not render' >&2
  exit 1
fi

printf 'API Helm values tests passed\n'
