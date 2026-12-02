#!/usr/bin/env sh
# Fails when openapi/openapi.yaml's info.version is not the version release-please
# last wrote to .release-please-manifest.json. release-please-config.json lists
# the spec under extra-files, so every release pull request moves both; a
# disagreement means the config lost that entry or someone edited one by hand.
set -eu
cd "$(dirname "$0")/.."

manifest=$(sed -n 's/^[[:space:]]*"\.":[[:space:]]*"\([^"]*\)".*/\1/p' .release-please-manifest.json)
spec=$(awk '
	/^[^ #]/ { in_info = ($0 ~ /^info:/) }
	in_info && /^  version:/ { sub(/^  version:[ ]*/, ""); gsub(/["'"'"' ]/, ""); print; exit }
' openapi/openapi.yaml)

# release-please rewrites the spec as a generic extra-file: only the lines between
# these markers change, so comments and formatting elsewhere survive.
block=$(awk '
	/^[^ #]/ { in_info = ($0 ~ /^info:/) }
	in_info && /^  version:/ { getline next_line; print prev; print next_line; exit }
	{ prev = $0 }
' openapi/openapi.yaml)
case $block in
*x-release-please-start-version*x-release-please-end*) ;;
*)
	echo "openapi/openapi.yaml: wrap info.version in x-release-please-start-version / x-release-please-end-version comments" >&2
	exit 1
	;;
esac

if [ -z "$manifest" ] || [ -z "$spec" ]; then
	echo "could not read both versions: manifest='$manifest', openapi/openapi.yaml info.version='$spec'" >&2
	exit 1
fi
if [ "$manifest" != "$spec" ]; then
	echo "openapi/openapi.yaml info.version is $spec but .release-please-manifest.json says $manifest" >&2
	echo "list the spec under extra-files in release-please-config.json and set both to the same version" >&2
	exit 1
fi
