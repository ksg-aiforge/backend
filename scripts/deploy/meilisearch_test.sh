#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "$0")/../.."
python3 - <<'PY'
from pathlib import Path
import yaml
resources = {doc['kind']: doc for doc in yaml.safe_load_all(Path('.helm/meilisearch.yaml').read_text())}
deployment = resources['Deployment']['spec']
pod = deployment['template']['spec']
server = pod['containers'][0]
assert deployment['replicas'] == 1 and deployment['strategy']['type'] == 'Recreate'
assert server['image'].rsplit(':', 1)[1].startswith('v')
assert resources['Service']['spec']['selector'] == deployment['selector']['matchLabels']
assert resources['Service']['spec']['type'] == 'ClusterIP'
assert resources['PersistentVolumeClaim']['metadata']['name'] == pod['volumes'][0]['persistentVolumeClaim']['claimName']
assert server['volumeMounts'][0]['mountPath'] == '/meili_data'
assert server['readinessProbe']['httpGet']['path'] == '/health'
assert next(e for e in server['env'] if e['name']=='MEILI_MASTER_KEY')['valueFrom']['secretKeyRef']['name']=='ai-forge-meili-server'
PY
