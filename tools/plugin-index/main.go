// Command plugin-index manages the key the plugin index is signed with. The index itself is built and signed in the registry repo (marmotdata/registry), from its plugins.yaml.
//
//	plugin-index keygen -id marmot-plugins-2026
//	PLUGIN_INDEX_SIGNING_KEY=... plugin-index sign -id marmot-plugins-2026 -in index.json -o index.json.sig
//	plugin-index verify -in index.json -sig index.json.sig
package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/plugin/index"
)

// signingKeyEnv holds the base64 Ed25519 or PKCS#8 ECDSA P-384 private key the index is signed with.
const signingKeyEnv = "PLUGIN_INDEX_SIGNING_KEY"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: plugin-index keygen|sign|verify [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "plugin-index:", err)
		os.Exit(1)
	}
}

func generateKeyPair(alg string) (pubB64, privB64 string, err error) {
	switch strings.ToLower(strings.TrimSpace(alg)) {
	case "", "ed25519":
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", "", err
		}
		return base64.StdEncoding.EncodeToString(pub), base64.StdEncoding.EncodeToString(priv), nil
	case "ecdsa-p384", "p384":
		priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			return "", "", err
		}
		pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		if err != nil {
			return "", "", err
		}
		privDER, err := x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return "", "", err
		}
		return base64.StdEncoding.EncodeToString(pubDER), base64.StdEncoding.EncodeToString(privDER), nil
	default:
		return "", "", fmt.Errorf("unsupported -alg %q: use ed25519 or ecdsa-p384", alg)
	}
}

func parsePrivateKey(encoded string) (crypto.Signer, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) == 0 {
		return nil, fmt.Errorf("%s must hold a base64 Ed25519 or PKCS#8 ECDSA P-384 private key", signingKeyEnv)
	}
	if len(raw) == ed25519.PrivateKeySize {
		return ed25519.PrivateKey(raw), nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s must hold a base64 Ed25519 or PKCS#8 ECDSA P-384 private key", signingKeyEnv)
	}
	switch key := parsed.(type) {
	case ed25519.PrivateKey:
		return key, nil
	case *ecdsa.PrivateKey:
		if key.Curve != elliptic.P384() {
			return nil, errors.New("ECDSA private key must use curve P-384")
		}
		return key, nil
	default:
		return nil, fmt.Errorf("%s must hold an Ed25519 or ECDSA P-384 private key", signingKeyEnv)
	}
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	id := fs.String("id", "", "key id, e.g. marmot-plugins-2026")
	alg := fs.String("alg", "ed25519", "key algorithm: ed25519 or ecdsa-p384")
	_ = fs.Parse(args)
	if *id == "" {
		return fmt.Errorf("-id is required")
	}
	pub, priv, err := generateKeyPair(*alg)
	if err != nil {
		return err
	}
	fmt.Printf("Add to internal/plugin/index/trusted_keys.json:\n  {\"key_id\": %q, \"public_key\": %q}\n\n", *id, pub)
	fmt.Printf("Store as the %s secret (keep it nowhere else):\n%s\n", signingKeyEnv, priv)
	return nil
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	id := fs.String("id", "", "id of the signing key, as listed in trusted_keys.json")
	in := fs.String("in", "index.json", "index to sign")
	out := fs.String("o", "index.json.sig", "signature output file")
	_ = fs.Parse(args)
	if *id == "" {
		return fmt.Errorf("-id is required")
	}

	signer, err := parsePrivateKey(os.Getenv(signingKeyEnv))
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sig, err := index.Sign(data, *id, signer)
	if err != nil {
		return err
	}

	// Check the signature against the keys this tree trusts, so a key mix-up fails here rather than on every Marmot.
	keys, err := index.TrustedKeys()
	if err != nil {
		return err
	}
	if _, err := index.Verify(data, sig, keys); err != nil {
		return fmt.Errorf("signed index does not verify against trusted_keys.json: %w", err)
	}
	return os.WriteFile(*out, sig, 0o600) //nolint:gosec // G703: the path is the operator's own -o flag
}

// verify checks an index and its signature the way Marmot does, against the keys this tree trusts or a given public key.
func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	in := fs.String("in", "index.json", "index to verify")
	sigPath := fs.String("sig", "index.json.sig", "detached signature")
	pub := fs.String("pub", "", "base64 public key to verify against instead of trusted_keys.json, with -id")
	id := fs.String("id", "", "key id for -pub")
	_ = fs.Parse(args)

	data, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(*sigPath)
	if err != nil {
		return err
	}
	keys, err := index.TrustedKeys()
	if err != nil {
		return err
	}
	if *pub != "" {
		key, err := index.ParsePublicKey(*pub)
		if err != nil {
			return fmt.Errorf("-pub: %w", err)
		}
		keys = []index.PublicKey{{ID: *id, Key: key}}
	}
	idx, err := index.Verify(data, sig, keys)
	if err != nil {
		return err
	}
	advisories := 0
	for _, p := range idx.Plugins {
		advisories += len(p.Advisories)
	}
	fmt.Printf("index %d verified: %d plugins, %d advisories, expires %s\n", idx.Version, len(idx.Plugins), advisories, idx.Expires.Format(time.RFC3339))
	return nil
}
