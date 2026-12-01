#!/usr/bin/env bash
#
# Launch smoke for the iOS till shell (ut-docs#3068), run by ios-ci.yml on a
# macOS runner after the unsigned simulator build. For each device type it:
# boots a simulator, installs and launches the app, waits until the Go till
# server INSIDE the app answers /healthz (the simulator shares the Mac's
# network stack, so the runner reaches the app's 0.0.0.0 bind on
# 127.0.0.1), checks the screenshot isn't a blank page, then backgrounds the
# app, brings it back and checks it is the SAME process and the till still
# answers. A compile-only gate can't see a server that never starts.
#
# ut-docs#7448: four devices, not two. The first iPhone and iPad the Xcode
# image lists, plus two the script creates on the newest runtime: an
# iPhone SE (3rd generation), the iOS 16+ phone floor at 375 x 667 pt, and
# the base iPad. After the launch / background / resume checks each device
# is relaunched on a seeded till (the demo catalogue, auth off) with
# -UTSmokeProbe, and the page it shows must be the sell screen with no
# horizontal overflow (ios-smoke-probe-check.py); the sell screen is
# screenshotted as <name>-sell.png. Devices the script created are deleted
# on exit; nothing else is touched.
#
# Not exercised here: iOS reclaiming a suspended app's listening socket
# (Apple TN2277) doesn't happen on a simulator, so the shell's
# restart-on-resume path is covered only by the device check
# (ut-docs#3070).
#
# Usage: ios-sim-smoke.sh <path/to/UniversalTill.app> <screenshot-dir>
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=scripts/ci/ios-sim-wait-drawn.sh
source "$here/ios-sim-wait-drawn.sh"

app="${1:?usage: ios-sim-smoke.sh <app> <screenshot-dir>}"
shots="${2:?usage: ios-sim-smoke.sh <app> <screenshot-dir>}"
bundle_id="com.universaltill.pos"
mkdir -p "$shots"

# The till's default port and the window internal/listenport moves up
# through when 8080 is busy.
ports=$(seq 8080 8100)

# Something already answering would mask an app whose server never starts.
assert_nothing_answers() {
  local port
  for port in $ports; do
    if curl -fsS -m 1 "http://127.0.0.1:${port}/healthz" >/dev/null 2>&1; then
      echo "::error:::${port} already answers /healthz before the app launched — the smoke can't tell the app's server from it"
      exit 1
    fi
  done
}

# The pid `simctl launch` prints ("com.universaltill.pos: 14644").
launch_pid() {
  xcrun simctl launch "$1" "$bundle_id" | awk -F': ' '{print $2}'
}

wait_for_till() {
  local deadline=$((SECONDS + ${1:-180}))
  local port
  while [ "$SECONDS" -lt "$deadline" ]; do
    for port in $ports; do
      if curl -fsS -m 2 "http://127.0.0.1:${port}/healthz" >/dev/null 2>&1; then
        echo "till answers on :${port}"
        return 0
      fi
    done
    sleep 2
  done
  return 1
}

# wait_for_drawn's shoot and check steps; $udid is the device in the loop.
shoot_sim() {
  xcrun simctl io "$udid" screenshot "$1" >/dev/null 2>&1
}
check_png() {
  swift "$here/ios-screenshot-check.swift" "$1"
}

# First available simulator whose name starts with $1 ("iPhone", "iPad"),
# on the newest runtime that supports the most device types: a stray
# single-device runtime (an image's "iPhone Duo" preview) is the last pick.
device_for() {
  python3 -c 'import json,subprocess,sys
want=sys.argv[1]
def sh(*a): return json.loads(subprocess.check_output(a))
rts=sh("xcrun","simctl","list","runtimes","-j")["runtimes"]
devs=sh("xcrun","simctl","list","devices","available","-j")["devices"]
def ver(r): return tuple(int(x) for x in r["version"].split("."))
rts=[r for r in rts if r.get("isAvailable") and "iOS" in r["identifier"]]
rts.sort(key=lambda r: (len(r["supportedDeviceTypes"]) > 1, ver(r), len(r["supportedDeviceTypes"])), reverse=True)
for r in rts:
    for d in devs.get(r["identifier"], []):
        if d["name"].startswith(want):
            print(d["udid"]); sys.exit(0)
sys.exit(1)' "$1"
}

# Devices this script created, deleted on exit (never anything else).
created=()
cleanup() {
  local u
  for u in ${created[@]+"${created[@]}"}; do
    xcrun simctl shutdown "$u" >/dev/null 2>&1 || true
    xcrun simctl delete "$u" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

# Create "$1" (a device-type id suffix list, first available wins) named
# "$2" on the newest runtime that supports it; prints the UDID. Fails naming
# the smallest iPhone type the image does have when none supports the type.
create_device() {
  local name="$2" pair type runtime
  pair="$(xcrun simctl list runtimes -j | python3 -c 'import json,sys
wanted=sys.argv[1].split(",")
rts=[r for r in json.load(sys.stdin)["runtimes"] if r.get("isAvailable") and "iOS" in r["identifier"]]
def ver(r): return tuple(int(x) for x in r["version"].split("."))
# Newest version first; of equal versions, the one supporting most types.
rts.sort(key=lambda r: (ver(r), len(r["supportedDeviceTypes"])), reverse=True)
for r in rts:
    have={d["identifier"].rsplit(".",1)[-1]: d["identifier"] for d in r["supportedDeviceTypes"]}
    for w in wanted:
        if w in have:
            print(have[w], r["identifier"]); sys.exit(0)
sys.exit(1)' "$1")" || return 1
  type="${pair% *}" runtime="${pair#* }"
  xcrun simctl create "$name" "$type" "$runtime"
}

# The iPhone SE (3rd generation) must exist: it is the 375 pt phone floor.
se_udid="$(create_device iPhone-SE-3rd-generation ut-smoke-se)" || {
  echo "::error::no available iOS runtime supports iPhone SE (3rd generation) (375 pt phone floor); smallest iPhone types on this image:"
  se_types="$(xcrun simctl list devicetypes | grep -i 'iPhone' || true)"
  sed -n 1,5p <<<"$se_types"
  exit 1
}
created+=("$se_udid")
ipad_udid="$(create_device iPad-A16,iPad--10th-generation-,iPad-10th-generation,iPad-9th-generation ut-smoke-ipad)" || {
  echo "::error::no available iOS runtime supports a base iPad (A16 / 10th / 9th generation)"
  exit 1
}
created+=("$ipad_udid")

# kind|udid|expected inner width ("" = any)
devices=(
  "iPhone|$(device_for iPhone || true)|"
  "iPad|$(device_for iPad || true)|"
  "iPhone-SE|$se_udid|375"
  "iPad-base|$ipad_udid|"
)

seed_bin=""
# Seed the app container's till data the way the e2e tills are seeded: the
# demo catalogue, so "/" is a real sell screen. The app must be stopped.
seed_container() {
  local data
  data="$(xcrun simctl get_app_container "$1" "$bundle_id" data)/Library/Application Support/till"
  mkdir -p "$data"
  if [ -z "$seed_bin" ]; then
    seed_bin="$(mktemp -d)/seed_demo"
    (cd "$here/../.." && go build -o "$seed_bin" ./e2e/seed_demo)
  fi
  UT_DATA_DIR="$data" "$seed_bin"
}

for entry in "${devices[@]}"; do
  IFS='|' read -r kind udid want_width <<<"$entry"
  [ -n "$udid" ] || { echo "::error::no available ${kind%%-*} simulator"; exit 1; }
  echo "== $kind ($udid)"
  xcrun simctl boot "$udid" || true # already booted on a re-run; bootstatus gates
  xcrun simctl bootstatus "$udid" -b
  xcrun simctl install "$udid" "$app"
  assert_nothing_answers
  pid="$(launch_pid "$udid")"
  if ! wait_for_till 180; then
    echo "::error::the till server inside the $kind app never answered /healthz"
    xcrun simctl spawn "$udid" log show --last 5m --predicate "process == \"UniversalTill\"" | tail -100 || true
    exit 1
  fi
  # A slow first boot draws the WebView well after the server answers
  # (ut-docs#5201): poll for a drawn page, fail only at the deadline.
  wait_for_drawn shoot_sim check_png "$shots/${kind}-launch.png" 60 3

  # Background (Settings to the front), wait, come back: the till must
  # still answer — as it was, or restarted by the shell's resume probe.
  xcrun simctl launch "$udid" com.apple.Preferences
  sleep 20
  again="$(launch_pid "$udid")"
  if [ "$again" != "$pid" ]; then
    echo "::error::the $kind app was relaunched (pid $pid -> $again) instead of resumed"
    exit 1
  fi
  if ! wait_for_till 60; then
    echo "::error::the $kind till did not answer after returning from the background"
    exit 1
  fi
  sleep 5
  xcrun simctl io "$udid" screenshot "$shots/${kind}-resumed.png"

  # Sell screen (ut-docs#7448): stop the app, seed its data, relaunch with
  # auth off and the probe, and assert on what the web view really shows.
  xcrun simctl terminate "$udid" "$bundle_id" || true
  sleep 2
  seed_container "$udid"
  container="$(xcrun simctl get_app_container "$udid" "$bundle_id" data)"
  report="$container/Library/Caches/ut-smoke-probe.json"
  rm -f "$report"
  SIMCTL_CHILD_UT_AUTH=off SIMCTL_CHILD_UT_UPDATE_CHECK=0 SIMCTL_CHILD_UT_LAN_DISCOVERY=0 \
    xcrun simctl launch "$udid" "$bundle_id" -UTStartPath / -UTSmokeProbe 1 >/dev/null
  deadline=$((SECONDS + 60))
  while [ ! -s "$report" ] && [ "$SECONDS" -lt "$deadline" ]; do sleep 2; done
  if [ ! -s "$report" ]; then
    echo "::error::the $kind app wrote no smoke probe report within 60 s"
    exit 1
  fi
  xcrun simctl io "$udid" screenshot "$shots/${kind}-sell.png"
  python3 "$here/ios-smoke-probe-check.py" "$report" ${want_width:+"$want_width"} ||
    { echo "::error::the $kind sell screen failed the probe (see ${kind}-sell.png)"; exit 1; }

  xcrun simctl terminate "$udid" "$bundle_id" || true
  xcrun simctl shutdown "$udid"
done
echo "iOS launch smoke passed"
