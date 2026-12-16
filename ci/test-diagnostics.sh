#!/bin/sh
# Black-box checks against the same final image that users run.
set -eu
IMAGE_NAME="${IMAGE_NAME:-hytale-server:test}"
test_dir="$(mktemp -d)"
trap 'rm -rf "$test_dir"' EXIT HUP INT TERM

# No entrypoint/server, network, writable root filesystem or console FIFO needed.
docker run --rm --network none --read-only --tmpfs /tmp \
  -e HYTALE_CONSOLE_PIPE=false --entrypoint hytale-cli "$IMAGE_NAME" doctor --help > "$test_dir/help"
grep -q 'Read-only local checks' "$test_dir/help"
set +e
docker run --rm --network none --read-only --tmpfs /tmp --memory 2g --cpus 1 \
  -e HYTALE_CONSOLE_PIPE=false -e JVM_XMX=2G \
  -e HYTALE_SERVER_SESSION_TOKEN=PRIVATE_SESSION_CANARY \
  -e HYTALE_SERVER_IDENTITY_TOKEN=PRIVATE_IDENTITY_CANARY \
  -e HYTALE_SESSION_TOKEN_BROKER_URL=https://PRIVATE_HOST_CANARY.invalid \
  --entrypoint hytale-cli "$IMAGE_NAME" report > "$test_dir/report" 2> "$test_dir/stderr"
result=$?
set -e
[ "$result" -eq 1 ] # Missing files and heap equal to memory limit.
jq -e '.schema_version == 1 and .status == "error" and .network_checks == false and (.architecture == "arm64" or .architecture == "amd64")' "$test_dir/report" >/dev/null
jq -e '.checks[] | select(.id == "resources.heap" and .status == "error")' "$test_dir/report" >/dev/null
jq -e '.checks[] | select(.id == "network.outbound" and .status == "unknown")' "$test_dir/report" >/dev/null
if grep -q 'PRIVATE_.*CANARY' "$test_dir/report" "$test_dir/stderr"; then
  echo 'Diagnostic output exposed an input canary' >&2
  exit 1
fi
set +e
docker run --rm --network none --entrypoint hytale-cli "$IMAGE_NAME" status --PRIVATE_OPTION_CANARY > "$test_dir/invalid" 2>&1
result=$?
set -e
[ "$result" -eq 2 ]
! grep -q PRIVATE_OPTION_CANARY "$test_dir/invalid"
echo 'Read-only diagnostic image tests passed.'

# Exercise the installed CLI, JSON contract and Doctor version source on both
# architectures. The stub uses a native shell, so stand in for QEMU on ARM64.
mkdir -p "$test_dir/update-data/.hytale-downloader"
chmod 0777 "$test_dir/update-data"
printf '%s\n' 2026.12.16-1234abc > "$test_dir/update-data/.hytale-version"
printf '%s\n' '{"refresh_token":"PRIVATE_UPDATE_CANARY"}' > "$test_dir/update-data/.hytale-downloader-credentials.json"
cat > "$test_dir/update-data/.hytale-downloader/hytale-downloader" <<'STUB'
#!/bin/sh
set -eu
[ -d .hytale-download-lock ]
[ "$*" = "-print-version -skip-update-check -patchline pre-release" ]
echo 2026.12.17-1234abc
STUB
printf '#!/bin/sh\nexec "$@"\n' > "$test_dir/update-data/qemu-x86_64-static"
chmod 0755 "$test_dir/update-data/qemu-x86_64-static" "$test_dir/update-data/.hytale-downloader/hytale-downloader"
docker run --rm --network none -v "$test_dir/update-data:/data" \
  -e PATH=/data:/usr/local/bin:/usr/bin:/bin -e HYTALE_CONSOLE_PIPE=false \
  -e HYTALE_DOWNLOADER_PATCHLINE=pre-release --entrypoint hytale-cli "$IMAGE_NAME" \
  update check --json > "$test_dir/update.json"
jq -e '.schema_version == 1 and .patchline == "pre-release" and
  .installed_version == "2026.12.16-1234abc" and .installed_version_source == "downloader_marker" and
  .available_version == "2026.12.17-1234abc" and .status == "different_version"' "$test_dir/update.json" >/dev/null
test ! -e "$test_dir/update-data/.hytale-download-lock"
if docker run --rm --network none -v "$test_dir/update-data:/data:ro" \
  --entrypoint hytale-cli "$IMAGE_NAME" doctor --json > "$test_dir/local.json"; then
  echo 'Expected Doctor to report the missing server files' >&2
  exit 1
fi
jq -e '.checks[] | select(.id == "updates.installed_version") |
  .details.version == "2026.12.16-1234abc" and .details.source == "downloader_marker"' "$test_dir/local.json" >/dev/null
