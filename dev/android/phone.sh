#!/usr/bin/env bash
# Android emulator (Pixel 8, Android 16, Chrome) for looking at Jumpdeck on a phone.
# Everything lives in this folder: sdk/ (Android SDK), home/ (AVD, logs), shots/ (screenshots); all gitignored.
#   ./phone.sh setup          download the SDK and system image, create the AVD (once, ~7 GB, needs /dev/kvm)
#   ./phone.sh start          boot it headless (WINDOW=1 shows the window), phone's localhost:5173/8080/18080 reach this machine's
#   ./phone.sh open [url]     open url in Chrome, BROWSER=firefox in Firefox (default http://localhost:18080, the dev stack)
#   ./phone.sh firefox        install the latest Firefox (its first-run screens need a few taps once)
#   ./phone.sh shot [file]    save a screenshot (default shots/<time>.png) and print its path
#   ./phone.sh adb …          run adb against the phone (input tap X Y, input text …, shell …)
#   ./phone.sh devtools [port]  Chrome DevTools protocol of the phone's Chrome on localhost:port (default 9222)
#   ./phone.sh stop
set -euo pipefail
cd "$(dirname "$0")"
export ANDROID_HOME=$PWD/sdk ANDROID_USER_HOME=$PWD/home ANDROID_AVD_HOME=$PWD/home/avd ANDROID_SERIAL=emulator-5554
TOOLS=https://dl.google.com/android/repository/commandlinetools-linux-17093898_latest.zip
IMAGE='system-images;android-36;google_apis;x86_64'
AVD=jumpdeck
adb() { "$ANDROID_HOME/platform-tools/adb" "$@"; }
sdk() { "$ANDROID_HOME/cmdline-tools/latest/bin/$1" "${@:2}"; }

case ${1:-} in
setup)
  [ -w /dev/kvm ] || { echo "/dev/kvm is not writable: enable virtualization / join the kvm group" >&2; exit 1; }
  if [ ! -x sdk/cmdline-tools/latest/bin/sdkmanager ]; then
    mkdir -p sdk/cmdline-tools
    curl -fsSLo sdk/tools.zip "$TOOLS"
    unzip -q sdk/tools.zip -d sdk/cmdline-tools && rm sdk/tools.zip
    mv sdk/cmdline-tools/cmdline-tools sdk/cmdline-tools/latest
  fi
  sdk sdkmanager platform-tools emulator "$IMAGE"
  sdk avdmanager list avd -c | grep -qx "$AVD" ||
    echo no | sdk avdmanager create avd -n "$AVD" -k "$IMAGE" -d pixel_8
  echo "ready: ./phone.sh start"
  ;;
start)
  if ! adb get-state >/dev/null 2>&1; then
    mkdir -p home
    # -no-snapshot: restoring a saved snapshot crashes this emulator right after loading (gfxstream GL errors).
    setsid nohup "$ANDROID_HOME/emulator/emulator" -avd "$AVD" -port 5554 -no-audio -no-boot-anim -no-metrics -no-snapshot \
      -gpu swangle_indirect $([ -n "${WINDOW:-}" ] || echo -no-window) >home/emulator.log 2>&1 &
  fi
  timeout 300 "$ANDROID_HOME/platform-tools/adb" wait-for-device shell \
    'until [ "$(getprop sys.boot_completed)" = 1 ]; do sleep 1; done' || { tail home/emulator.log >&2; exit 1; }
  for p in 5173 8080 18080; do adb reverse tcp:$p tcp:$p >/dev/null; done
  # Chrome reads these flags only as the debug app; skips its first-run screens. The grant skips its notification prompt.
  adb shell pm grant com.android.chrome android.permission.POST_NOTIFICATIONS
  adb shell 'echo "_ --disable-fre --no-default-browser-check --no-first-run" > /data/local/tmp/chrome-command-line'
  adb shell am set-debug-app --persistent com.android.chrome
  echo "booted (log: home/emulator.log)"
  ;;
open)
  [ "${BROWSER:-}" = firefox ] && pkg=org.mozilla.firefox || pkg=com.android.chrome
  adb shell am start -a android.intent.action.VIEW -d "'${2:-http://localhost:18080}'" $pkg >/dev/null
  ;;
firefox)
  v=$(curl -fsS https://ftp.mozilla.org/pub/fenix/releases/ | grep -oE 'releases/[0-9.]+/' | cut -d/ -f2 | sort -V | tail -1)
  mkdir -p home
  curl -fLo home/firefox.apk "https://ftp.mozilla.org/pub/fenix/releases/$v/android/fenix-$v-android-x86_64/fenix-$v.multi.android-x86_64.apk"
  adb install -r home/firefox.apk >/dev/null && rm home/firefox.apk && echo "Firefox $v installed"
  ;;
shot)
  f=${2:-shots/$(date +%Y%m%d-%H%M%S).png}
  mkdir -p "$(dirname "$f")"
  adb exec-out screencap -p >"$f"
  echo "$f"
  ;;
adb) adb "${@:2}" ;;
devtools) adb forward tcp:"${2:-9222}" localabstract:chrome_devtools_remote >/dev/null && echo "http://localhost:${2:-9222}/json" ;;
# Return once the emulator is gone; kill it when adb can't reach it (hung or half-booted).
stop) { adb emu kill && timeout 60 "$ANDROID_HOME/platform-tools/adb" wait-for-disconnect; } || pkill -f "emulator.*-avd $AVD" || true ;;
*) sed -n '2,11p' "$0" | sed 's/^# \{0,1\}//'; exit 1 ;;
esac
