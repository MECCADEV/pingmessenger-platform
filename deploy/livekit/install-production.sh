#!/usr/bin/env bash
set -euo pipefail

repo_root=$(git rev-parse --show-toplevel)
namespace=${LIVEKIT_NAMESPACE:-video-calls}
api_namespace=${API_NAMESPACE:-pingmessenger}
api_host=${API_HOST:-api-platform-pingmessenger.meainternal.com}

command -v kubectl >/dev/null
command -v helm >/dev/null
command -v openssl >/dev/null
kubectl get nodes -l role=livekit -o name | rg -q . || {
  echo "No role=livekit nodes found. Run provision-public-nodegroup.sh first." >&2
  exit 1
}

kubectl create namespace "$namespace" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
if kubectl -n "$namespace" get secret livekit-api-keys >/dev/null 2>&1; then
  kubectl -n "$api_namespace" get secret pingmessenger-livekit-runtime >/dev/null || {
    echo "LiveKit keys already exist but the platform runtime secret is missing; refusing to rotate keys." >&2
    exit 1
  }
  kubectl -n "$api_namespace" patch secret pingmessenger-livekit-runtime --type=merge \
    -p "$(jq -cn --arg url "http://livekit-media.${namespace}.svc.cluster.local:80" --arg client "wss://${api_host}" '{stringData:{LIVEKIT_URL:$url,LIVEKIT_CLIENT_URL:$client}}')" >/dev/null
else
  if kubectl -n "$api_namespace" get secret pingmessenger-livekit-runtime >/dev/null 2>&1; then
    echo "Platform LiveKit runtime secret already exists without the LiveKit key secret; refusing to replace either." >&2
    exit 1
  fi
  keys_file=$(mktemp)
  trap 'rm -f "$keys_file"' EXIT
  api_key="lk$(openssl rand -hex 8)"
  api_secret=$(openssl rand -hex 32)
  printf 'livekit-%s: "%s"\n' "$api_key" "$api_secret" >"$keys_file"
  kubectl -n "$namespace" create secret generic livekit-api-keys \
    --from-file=keys.yaml="$keys_file" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$api_namespace" create secret generic pingmessenger-livekit-runtime \
    --from-literal=LIVEKIT_URL="http://livekit-media.${namespace}.svc.cluster.local:80" \
    --from-literal=LIVEKIT_CLIENT_URL="wss://${api_host}" \
    --from-literal=LIVEKIT_API_KEY="livekit-${api_key}" \
    --from-literal=LIVEKIT_API_SECRET="$api_secret" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi

helm repo add livekit https://helm.livekit.io >/dev/null 2>&1 || true
helm repo update livekit >/dev/null
helm upgrade --install livekit livekit/livekit-server \
  --version 1.9.0 \
  --namespace "$namespace" \
  --values "$repo_root/deploy/livekit/values-production.yaml" \
  --wait --timeout 15m

kubectl apply -f "$repo_root/deploy/livekit/pingmessenger-api-route.yaml"
for _ in $(seq 1 30); do
  conditions=$(kubectl -n "$namespace" get httproute pingmessenger-livekit-signaling -o json | jq -c '.status.parents[0].conditions // []')
  accepted=$(jq -r 'map(select(.type == "Accepted" and .status == "True")) | length' <<<"$conditions")
  resolved=$(jq -r 'map(select(.type == "ResolvedRefs" and .status == "True")) | length' <<<"$conditions")
  [[ "$accepted" == 1 && "$resolved" == 1 ]] && break
  sleep 3
done
[[ "$accepted" == 1 && "$resolved" == 1 ]] || {
  echo "LiveKit signaling HTTPRoute was not accepted or its service reference did not resolve." >&2
  exit 1
}
kubectl -n "$namespace" rollout status deployment/livekit-media --timeout=10m
echo "LiveKit server and signaling route are ready. The platform API secret is in namespace ${api_namespace}; deploy the API image to activate calls."
