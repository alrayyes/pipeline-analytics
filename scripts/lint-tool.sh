#!/usr/bin/env bash
# Runs hadolint or golangci-lint from its pinned image, the one entry point
# the hooks and CI both call (rules/linting.md, "Tools come from images"). A
# machine needs Docker and nothing else, and there is no host fallback.
#
#   lint-tool.sh hadolint
#   lint-tool.sh golangci-lint [golangci-lint run arguments]
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

# renovate: datasource=docker depName=hadolint/hadolint
HADOLINT_IMAGE="hadolint/hadolint:v2.15.1@sha256:32dac94127fd60b7b7e3fbfc65e1383b9b5e25c9bfd7b8536de7a539fe68a12d"
# renovate: datasource=docker depName=golangci/golangci-lint
GOLANGCI_LINT_IMAGE="golangci/golangci-lint:v2.13.2@sha256:ba07dffad130794ae79ebaa0056809d18c0168f3f846480ffd3eb6c04578b83d"

tool="${1:?usage: lint-tool.sh <hadolint|golangci-lint> [args...]}"
shift

if ! command -v docker >/dev/null 2>&1; then
	echo "lint-tool: $tool runs from its image, and docker is not on PATH" >&2
	exit 127
fi

case "$tool" in
hadolint)
	exec docker run --rm -i -v "$PWD/.hadolint.yaml:/.hadolint.yaml:ro" \
		"$HADOLINT_IMAGE" hadolint --config /.hadolint.yaml - <Dockerfile
	;;
golangci-lint)
	[ "$#" -gt 0 ] || set -- ./...
	# Docker creates a missing mount source as root, so make them first.
	mkdir -p "$HOME/.cache/go-build-docker" "$HOME/.cache/golangci-lint-docker"
	exec docker run --rm --user "$(id -u):$(id -g)" \
		-v "$PWD:/src" -w /src \
		-e GOCACHE=/gocache -v "$HOME/.cache/go-build-docker:/gocache" \
		-e GOLANGCI_LINT_CACHE=/cache -v "$HOME/.cache/golangci-lint-docker:/cache" \
		"$GOLANGCI_LINT_IMAGE" golangci-lint run "$@"
	;;
*)
	echo "lint-tool: unknown tool '$tool'" >&2
	exit 64
	;;
esac
