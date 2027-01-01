// release writes the signed update.json for a folder holding PyroSync.exe, pyrosync and PyroSync.apk.
//
//	go run ./tools/release keygen release.key          make a signing key (keep it private) and print the public half
//	go run ./tools/release public release.key          print the public half of a key
//	go run ./tools/release sign release.key 1.3.0 dir  sign the programs in dir
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "keygen" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		check(err)
		check(os.WriteFile(os.Args[2], []byte(base64.StdEncoding.EncodeToString(priv.Seed())), 0o600))
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "public" {
		raw, err := os.ReadFile(os.Args[2])
		check(err)
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		check(err)
		if len(seed) != ed25519.SeedSize {
			check(fmt.Errorf("that isn't a signing key"))
		}
		fmt.Println(base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)))
		return
	}
	if len(os.Args) != 5 || os.Args[1] != "sign" {
		check(fmt.Errorf("usage: release keygen FILE | release sign KEYFILE VERSION DIR"))
	}
	raw, err := os.ReadFile(os.Args[2])
	check(err)
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	check(err)
	type file struct {
		Name string `json:"name"`
		Hash string `json:"hash"`
		Size int64  `json:"size"`
	}
	files := map[string]file{}
	for system, name := range map[string]string{"windows/amd64": "PyroSync.exe", "linux/amd64": "pyrosync", "android/arm64": "PyroSync.apk"} {
		b, err := os.ReadFile(filepath.Join(os.Args[4], name))
		if os.IsNotExist(err) {
			continue
		}
		check(err)
		h := sha256.Sum256(b)
		files[system] = file{name, hex.EncodeToString(h[:]), int64(len(b))}
	}
	m, err := json.Marshal(map[string]any{"version": os.Args[3], "files": files})
	check(err)
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), m)
	out, err := json.MarshalIndent(map[string]string{"manifest": string(m), "sig": base64.StdEncoding.EncodeToString(sig)}, "", "  ")
	check(err)
	check(os.WriteFile(filepath.Join(os.Args[4], "update.json"), out, 0o644))
	fmt.Println("signed", len(files), "programs for", os.Args[3])
}
