package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/marmotdata/marmot/internal/plugin/index"
)

func TestGenerateParseAndVerifyAlgorithms(t *testing.T) {
	data := []byte(`{"version": 1, "expires": "2999-01-01T00:00:00Z", "plugins": {}}`)
	for _, alg := range []string{"ed25519", "ecdsa-p384"} {
		t.Run(alg, func(t *testing.T) {
			pubB64, privB64, err := generateKeyPair(alg)
			if err != nil {
				t.Fatalf("generateKeyPair(%s): %v", alg, err)
			}
			signer, err := parsePrivateKey(privB64)
			if err != nil {
				t.Fatalf("parsePrivateKey(%s): %v", alg, err)
			}
			pub, err := index.ParsePublicKey(pubB64)
			if err != nil {
				t.Fatalf("ParsePublicKey(%s): %v", alg, err)
			}
			sig, err := index.Sign(data, "k-"+alg, signer)
			if err != nil {
				t.Fatalf("Sign(%s): %v", alg, err)
			}

			dir := t.TempDir()
			inPath := filepath.Join(dir, "index.json")
			sigPath := filepath.Join(dir, "index.json.sig")
			if err := os.WriteFile(inPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sigPath, sig, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := index.Verify(data, sig, []index.PublicKey{{ID: "k-" + alg, Key: pub}}); err != nil {
				t.Fatalf("index.Verify(%s): %v", alg, err)
			}
			if err := verify([]string{"-in", inPath, "-sig", sigPath, "-pub", pubB64, "-id", "k-" + alg}); err != nil {
				t.Fatalf("verify CLI (%s): %v", alg, err)
			}
		})
	}

	if _, _, err := generateKeyPair("ecdsa-p256"); err == nil {
		t.Fatal("expected unsupported algorithm to fail")
	}
	if _, err := parsePrivateKey("not-base64!!!"); err == nil {
		t.Fatal("expected invalid private key to fail")
	}
}
