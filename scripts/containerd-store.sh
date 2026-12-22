#!/bin/sh
# Switches a GitHub-hosted runner's Docker to the containerd image store, which keeps the index and provenance a build
# makes, so that what is pushed is what was built and checked. For CI only: it restarts Docker (needs sudo).
set -eu
config=/etc/docker/daemon.json
[ -f "$config" ] || echo '{}' | sudo tee "$config" >/dev/null
jq '.features["containerd-snapshotter"] = true' "$config" >"$RUNNER_TEMP/daemon.json"
sudo cp "$RUNNER_TEMP/daemon.json" "$config"
sudo systemctl restart docker
docker info --format '{{.DriverStatus}}' | grep -F io.containerd.snapshotter
df -h /
