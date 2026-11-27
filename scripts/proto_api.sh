#!/usr/bin/env bash

set -euo pipefail

mode=${1:?usage: proto_api.sh lint|generate}
case "$mode" in
  lint | generate) ;;
  *) echo "usage: proto_api.sh lint|generate" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd -P)
ref=${API_PROTO_REF:?API_PROTO_REF is required}
repo_url=${API_PROTO_REPO:?API_PROTO_REPO is required}
input=${PROTO_INPUT:-}

if [[ ! $ref =~ ^[0-9a-f]{40}$ ]]; then
  echo "API_PROTO_REF must be a full lowercase SHA" >&2
  exit 1
fi

checkout=$input
clone=""
stage=""
previous=""
destination="$root/gen/procurement/v1"

cleanup() {
  if [[ -n $previous && -d $previous && ! -e $destination ]]; then
    mv -- "$previous" "$destination"
  fi
  [[ -z $stage ]] || rm -rf -- "$stage"
  [[ -z $clone ]] || rm -rf -- "$clone"
}
trap cleanup EXIT

if [[ -z $checkout ]]; then
  cache_root=${XDG_CACHE_HOME:-${HOME:?HOME is required}/.cache}/codex-tmp
  mkdir -p "$cache_root"
  clone=$(mktemp -d "$cache_root/api-proto.XXXXXX")
  checkout=$clone
  git clone --no-checkout "$repo_url" "$checkout"
  git -C "$checkout" fetch --depth=1 origin "$ref"
fi

if ! actual=$(git -C "$checkout" rev-parse "$ref^{commit}" 2>/dev/null); then
  echo "API checkout does not contain pinned API_PROTO_REF" >&2
  exit 1
fi
if [[ $actual != "$ref" ]]; then
  echo "API checkout does not contain pinned API_PROTO_REF" >&2
  exit 1
fi

if [[ $mode == lint ]]; then
  git -C "$checkout" archive "$ref" | buf lint '-#format=tar'
  exit 0
fi

mkdir -p "$root/target"
stage=$(mktemp -d "$root/target/proto-stage.XXXXXX")
git -C "$checkout" archive "$ref" |
  (cd "$stage" && buf generate '-#format=tar' --template "$root/buf.gen.api.yaml")

generated="$stage/gen/procurement/v1"
if [[ ! -d $generated ]]; then
  echo "generator did not produce gen/procurement/v1" >&2
  exit 1
fi

mkdir -p "$(dirname "$destination")"
if [[ -e $destination ]]; then
  previous="$stage/previous"
  mv -- "$destination" "$previous"
fi
if ! mv -- "$generated" "$destination"; then
  [[ -z $previous || ! -d $previous ]] || mv -- "$previous" "$destination"
  previous=""
  exit 1
fi
