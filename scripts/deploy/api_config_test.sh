#!/usr/bin/env bash

set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
script="$root/scripts/deploy/api_config.sh"
source_config="$root/scripts/deploy/api-config/testdata/agent.yaml"
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
yaml_json="$fixture/yaml-json"
cat >"$yaml_json" <<'PYTHON'
#!/usr/bin/env python3
import json
import sys

import yaml

with open(sys.argv[1], encoding="utf-8") as source:
    json.dump(yaml.safe_load(source), sys.stdout)
PYTHON
chmod +x "$yaml_json"

sha=0123456789abcdef0123456789abcdef01234567
manifest="$fixture/configmap.yaml"
bash "$script" render "$source_config" "$sha" "$manifest"

"$yaml_json" "$manifest" >"$fixture/configmap.json"
name=$(jq -er '.metadata.name' "$fixture/configmap.json")
[[ $name =~ ^ai-forge-api-config-0123456789ab-[0-9a-f]{24}$ ]]
jq -e '
  .immutable == true and
  .metadata.labels["app.kubernetes.io/managed-by"] == "ai-forge-ci" and
  .metadata.annotations["ai-forge/commit-sha"] == "0123456789abcdef0123456789abcdef01234567" and
  (.data | keys) == ["api.yaml"]
' "$fixture/configmap.json" >/dev/null
jq -jr '.data["api.yaml"]' "$fixture/configmap.json" >"$fixture/api.yaml"

for secret in raw-user raw-password raw-s3 raw-qualification raw-query raw-select raw-embedder /arbitrary; do
  if grep -Fq "$secret" "$fixture/api.yaml"; then
    printf 'unsafe source value leaked into API config: %s\n' "$secret" >&2
    exit 1
  fi
done
grep -Fqx '  userFile: /var/run/ai-forge/cockroach/username' "$fixture/api.yaml"
grep -Fqx '  passwordFile: /var/run/ai-forge/cockroach/password' "$fixture/api.yaml"
grep -Fqx '  caCert: /var/run/ai-forge/cockroach/ca.crt' "$fixture/api.yaml"
grep -Fqx '  requireVersionSettings: true' "$fixture/api.yaml"
grep -Fqx '    - https://softline.ksg.rocks' "$fixture/api.yaml"
grep -Fqx '      secondStage:' "$fixture/api.yaml"
grep -Fqx '        model: "openai/gpt-oss-120b"' "$fixture/api.yaml"
for unsafe in price converterUrl; do
  if grep -Fq "$unsafe" "$fixture/api.yaml"; then
    printf 'cascade prices or converter leaked into API config: %s\n' "$unsafe" >&2
    exit 1
  fi
done
if grep -q '^s3:' "$fixture/api.yaml"; then
  echo 'S3 configuration belongs to the shared agent YAML' >&2
  exit 1
fi

sed '/readinessProbeKey:/d' "$source_config" >"$fixture/no-s3-probe.yaml"
if bash "$script" render "$fixture/no-s3-probe.yaml" "$sha" "$fixture/no-s3-probe-output.yaml"; then
  echo 'S3 configuration without an object to probe was accepted' >&2
  exit 1
fi
bash "$script" render "$source_config" "$sha" "$fixture/same.yaml"
same_name=$("$yaml_json" "$fixture/same.yaml" | jq -er '.metadata.name')
[[ $same_name == "$name" ]]
sed 's/model: matching-model/model: matching-model-v2/' "$source_config" >"$fixture/changed-agent.yaml"
bash "$script" render "$fixture/changed-agent.yaml" "$sha" "$fixture/changed.yaml"
changed_name=$("$yaml_json" "$fixture/changed.yaml" | jq -er '.metadata.name')
[[ $changed_name != "$name" ]]

sed 's#/var/run/ai-forge/cockroach/username#/arbitrary/username#' "$source_config" >"$fixture/bad-ref.yaml"
if bash "$script" render "$fixture/bad-ref.yaml" "$sha" "$fixture/bad-ref-output.yaml"; then
  echo 'arbitrary credential file reference was accepted' >&2
  exit 1
fi
awk '{print} /^    subjectFirst:$/ {print "      percent: 20"}' "$source_config" >"$fixture/percent.yaml"
if bash "$script" render "$fixture/percent.yaml" "$sha" "$fixture/percent-output.yaml"; then
  echo 'the removed subjectFirst.percent was accepted' >&2
  exit 1
fi
sed '/maxTokens: 2800/d' "$source_config" >"$fixture/missing-version.yaml"
if bash "$script" render "$fixture/missing-version.yaml" "$sha" "$fixture/missing-output.yaml"; then
  echo 'incomplete version settings were accepted' >&2
  exit 1
fi

export PATH="$fixture/bin:$PATH" API_CONFIG_TEST_FIXTURE="$fixture" API_CONFIG_TEST_YAML_JSON="$yaml_json"
mkdir -p "$fixture/bin"
cat >"$fixture/bin/kubectl" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
fixture=${API_CONFIG_TEST_FIXTURE:?}
printf '%s\n' "$*" >>"$fixture/kubectl.calls"
[[ $1 == --namespace && $2 == ai-forge ]]
shift 2
case "$1" in
  get)
    if [[ ! -s $fixture/stored.yaml ]]; then
      exit 0
    fi
    "$API_CONFIG_TEST_YAML_JSON" "$fixture/stored.yaml" |
      if [[ ${API_CONFIG_EXISTING_MODE:-valid} == mismatch ]]; then
        jq '.metadata.annotations["ai-forge/config-sha256"] = "bad"'
      else
        cat
      fi
    ;;
  create)
    cp "$3" "$fixture/stored.yaml"
    printf 'configmap/%s\n' "$("$API_CONFIG_TEST_YAML_JSON" "$3" | jq -er '.metadata.name')"
    ;;
  *) exit 97 ;;
esac
MOCK
chmod +x "$fixture/bin/kubectl"
: >"$fixture/kubectl.calls"
export CI_COMMIT_SHA=$sha NAMESPACE=ai-forge
published=$(bash "$script" publish "$source_config")
[[ $published == "$name" ]]
published=$(bash "$script" publish "$source_config")
[[ $published == "$name" ]]
[[ $(grep -c '^--namespace ai-forge create ' "$fixture/kubectl.calls") == 1 ]]
if API_CONFIG_EXISTING_MODE=mismatch bash "$script" publish "$source_config"; then
  echo 'mismatched immutable ConfigMap was accepted' >&2
  exit 1
fi
before=$(wc -l <"$fixture/kubectl.calls")
if bash "$script" publish "$fixture/bad-ref.yaml"; then
  echo 'invalid source reached publish' >&2
  exit 1
fi
after=$(wc -l <"$fixture/kubectl.calls")
[[ $before == "$after" ]]

printf 'API config delivery tests passed\n'
