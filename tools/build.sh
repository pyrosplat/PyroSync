#!/bin/bash
# Builds and signs a release into dist/. KEYS is a private folder, outside this repo, with release.key,
# pyrosync.keystore and password.txt. See android/build.sh for what the Android part needs.
#   KEYS=~/pyrosync-keys ANDROID_JAR=~/android.jar tools/build.sh
set -euo pipefail
cd "$(dirname "$0")/.."
: "${KEYS:?set KEYS to the folder with your signing keys}" "${ANDROID_JAR:?set ANDROID_JAR}"
KEYS=$(realpath "$KEYS"); ANDROID_JAR=$(realpath "$ANDROID_JAR"); D=dist/PyroSync
mkdir -p $D
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o $D/pyrosync ./app
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o $D/PyroSync.exe ./app
KEYPASS=$(cat "$KEYS/password.txt") KEYSTORE=$KEYS/pyrosync.keystore ANDROID_JAR=$ANDROID_JAR bash android/build.sh
cp android/PyroSync.apk THIRD_PARTY.md $D/
sed -E '/^(!\[|<img)/,+1d' README.md > $D/README.md # without the pictures
go run ./tools/release sign "$KEYS/release.key" "$($D/pyrosync -version)" $D
cp $D/PyroSync.apk dist/
(cd dist && zip -qrFS PyroSync.zip PyroSync)
ls -la dist/*.zip dist/*.apk
