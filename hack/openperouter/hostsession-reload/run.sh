#!/bin/bash
set -euo pipefail

fixtureDir=$(cd "$(dirname "$0")" && pwd)
outputDir=${1:?usage: bash run.sh NEW_RESULTS_DIR [CONFIG_DIR] [OBSERVE_TCP]}
configDir=${2:-$fixtureDir}
configDir=$(cd "$configDir" && pwd)
observe=${3:-false}
mkdir "$outputDir"
outputDir=$(cd "$outputDir" && pwd)
dockerConfig=$(mktemp -d "${TMPDIR:-/tmp}/hostsession-docker.XXXXXX")
image=quay.io/frrouting/frr:10.6.0
for mode in cold reload empty; do
    mkdir "$outputDir/$mode"
    docker --config "$dockerConfig" run --rm --privileged --network none \
        --entrypoint /bin/bash \
        -v "$configDir:/lab:ro" -v "$outputDir/$mode:/out" \
        -v "$fixtureDir/probe.sh:/probe.sh:ro" \
        -v "$fixtureDir/observer.py:/observer.py:ro" \
        "$image" /probe.sh "$mode" "$observe" >"$outputDir/$mode.log" 2>&1
done
python3 "$fixtureDir/check.py" "$outputDir" cold reload empty
