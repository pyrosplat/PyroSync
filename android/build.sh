#!/bin/bash
# Builds PyroSync.apk. Needs Go, a JDK, aapt, dalvik-exchange (dx), zipalign and apksigner, plus an android.jar (API 34).
#   ANDROID_JAR=android.jar KEYSTORE=pyrosync.keystore KEYPASS=... ./build.sh
set -euo pipefail
cd "$(dirname "$0")"
O=build; mkdir -p $O/gen $O/classes $O/res $O/apk/lib/arm64-v8a
cp -r res/. $O/res/
sed -i "s#<string name=\"server\" translatable=\"false\">[^<]*#<string name=\"server\" translatable=\"false\">${SERVER:-}#" $O/res/values/values.xml
(cd .. && CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o android/$O/apk/lib/arm64-v8a/libpyrosync.so ./app)
aapt package -f -M AndroidManifest.xml -S $O/res -I "$ANDROID_JAR" -J $O/gen -F $O/base.apk
javac -nowarn --release 8 -cp "$ANDROID_JAR" -d $O/classes $(find src $O/gen -name '*.java')
dalvik-exchange --dex --min-sdk-version=26 --output=$O/apk/classes.dex $O/classes
cp $O/base.apk $O/raw.apk
(cd $O/apk && zip -q -X ../raw.apk classes.dex lib/arm64-v8a/libpyrosync.so)
zipalign -f -p 4 $O/raw.apk $O/aligned.apk
apksigner sign --ks "$KEYSTORE" --ks-pass env:KEYPASS --min-sdk-version 26 --out PyroSync.apk $O/aligned.apk
apksigner verify --min-sdk-version 26 PyroSync.apk && ls -la PyroSync.apk
