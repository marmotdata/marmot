package index

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func testPlugin() Plugin {
	return Plugin{
		Versions: []Version{
			{Version: "0.3.0", Digest: "sha256:a"},
			{Version: "0.3.1", Digest: "sha256:b"},
			{Version: "0.3.2", Digest: "sha256:c", Yanked: true},
			{Version: "0.4.0", Digest: "sha256:d", MarmotVersion: ">=0.20.0"},
			{Version: "0.3.3", Digest: "sha256:e"},
		},
		Advisories: []Advisory{{ID: "MPA-1", Severity: "high", Affected: "<0.3.1", Fixed: "0.3.1"}},
	}
}

func TestInstallableSkipsYankedAndIncompatible(t *testing.T) {
	got := testPlugin().Installable("0.15.0")
	want := []string{"0.3.3", "0.3.1", "0.3.0"}
	if len(got) != len(want) {
		t.Fatalf("Installable = %v, want %v", got, want)
	}
	for i, v := range got {
		if v.Version != want[i] {
			t.Errorf("Installable[%d] = %s, want %s", i, v.Version, want[i])
		}
	}
}

func TestUpgradeChoices(t *testing.T) {
	p := testPlugin()
	if a := p.Affecting("0.3.0"); len(a) != 1 {
		t.Errorf("Affecting(0.3.0) = %v, want MPA-1", a)
	}
	if a := p.Affecting("0.3.1"); len(a) != 0 {
		t.Errorf("Affecting(0.3.1) = %v, want none", a)
	}
	if v, ok := p.SecurityFix("0.3.0", "0.15.0"); !ok || v.Version != "0.3.1" {
		t.Errorf("SecurityFix = %v %v, want 0.3.1", v.Version, ok)
	}
	if v, ok := p.LatestPatch("0.3.0", "0.15.0"); !ok || v.Version != "0.3.3" {
		t.Errorf("LatestPatch = %v %v, want 0.3.3", v.Version, ok)
	}
	if v, ok := p.Latest("0.15.0"); !ok || v.Version != "0.3.3" {
		t.Errorf("Latest on 0.15 = %v %v, want 0.3.3", v.Version, ok)
	}
	if v, ok := p.Latest("0.20.0"); !ok || v.Version != "0.4.0" {
		t.Errorf("Latest on 0.20 = %v %v, want 0.4.0", v.Version, ok)
	}
}

func TestVerify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := []PublicKey{{ID: "k1", Key: pub}}
	data := []byte(`{"version": 7, "expires": "2999-01-01T00:00:00Z", "plugins": {}}`)

	sig, err := Sign(data, "k1", priv)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := Verify(data, sig, keys)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if idx.Version != 7 {
		t.Errorf("Version = %d, want 7", idx.Version)
	}

	tampered := []byte(`{"version": 8, "expires": "2999-01-01T00:00:00Z", "plugins": {}}`)
	if _, err := Verify(tampered, sig, keys); !errors.Is(err, ErrUntrusted) {
		t.Errorf("tampered index: err = %v, want ErrUntrusted", err)
	}

	_, other, _ := ed25519.GenerateKey(rand.Reader)
	foreign, _ := Sign(data, "k1", other)
	if _, err := Verify(data, foreign, keys); !errors.Is(err, ErrUntrusted) {
		t.Errorf("foreign key: err = %v, want ErrUntrusted", err)
	}
}

func TestVerifyECDSAP384AndKeyRotation(t *testing.T) {
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p384Priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&p384Priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	parsedPub, err := ParsePublicKey(base64.StdEncoding.EncodeToString(spki))
	if err != nil {
		t.Fatalf("ParsePublicKey P-384: %v", err)
	}

	keys := []PublicKey{
		{ID: "ed-2026", Key: edPub},
		{ID: "p384-2027", Key: parsedPub},
	}
	data := []byte(`{"version": 11, "expires": "2999-01-01T00:00:00Z", "plugins": {}}`)

	edSig, err := Sign(data, "ed-2026", edPriv)
	if err != nil {
		t.Fatalf("Sign Ed25519: %v", err)
	}
	if _, err := Verify(data, edSig, keys); err != nil {
		t.Fatalf("Verify Ed25519 in mixed keyring: %v", err)
	}

	p384Sig, err := Sign(data, "p384-2027", p384Priv)
	if err != nil {
		t.Fatalf("Sign P-384: %v", err)
	}
	idx, err := Verify(data, p384Sig, keys)
	if err != nil {
		t.Fatalf("Verify P-384: %v", err)
	}
	if idx.Version != 11 {
		t.Errorf("Version = %d, want 11", idx.Version)
	}

	tampered := []byte(`{"version": 12, "expires": "2999-01-01T00:00:00Z", "plugins": {}}`)
	if _, err := Verify(tampered, p384Sig, keys); !errors.Is(err, ErrUntrusted) {
		t.Errorf("tampered P-384 index: err = %v, want ErrUntrusted", err)
	}

	otherP384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	foreignSig, err := Sign(data, "p384-2027", otherP384)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(data, foreignSig, keys); !errors.Is(err, ErrUntrusted) {
		t.Errorf("foreign P-384 key: err = %v, want ErrUntrusted", err)
	}

	p256Priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Sign(data, "p256", p256Priv); err == nil {
		t.Error("Sign accepted an ECDSA P-256 key")
	}
	p256SPKI, err := x509.MarshalPKIXPublicKey(&p256Priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString(p256SPKI)); err == nil {
		t.Error("ParsePublicKey accepted an ECDSA P-256 key")
	}
}

func TestTrustedKeysParse(t *testing.T) {
	keys, err := TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("no trusted keys built in")
	}
}

func TestVerifyRefusesIndexWithoutExpiry(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	data := []byte(`{"version": 7, "plugins": {}}`)
	sig, _ := Sign(data, "k1", priv)
	if _, err := Verify(data, sig, []PublicKey{{ID: "k1", Key: pub}}); err == nil {
		t.Error("an index without an expiry was accepted")
	}
}

func TestCommunityBlocks(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := []PublicKey{{ID: "k1", Key: pub}}
	verify := func(data string) *Index {
		t.Helper()
		sig, err := Sign([]byte(data), "k1", priv)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := Verify([]byte(data), sig, keys)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		return idx
	}

	t.Run("an index without the key has no blocks", func(t *testing.T) {
		idx := verify(`{"version": 7, "expires": "2999-01-01T00:00:00Z", "plugins": {"postgresql": {"versions": [{"version": "0.3.0", "digest": "sha256:a"}]}}}`)
		if idx.CommunityBlocks != nil {
			t.Errorf("CommunityBlocks = %+v, want none", idx.CommunityBlocks)
		}
		if _, ok := idx.Plugins["postgresql"]; !ok {
			t.Error("core plugin missing")
		}
	})

	t.Run("blocks are read", func(t *testing.T) {
		idx := verify(`{"version": 8, "expires": "2999-01-01T00:00:00Z", "plugins": {},
			"community_blocks": {
				"publishers": [{"owner_id": 4411, "reason": "malware"}],
				"plugins": {"kelp-data/snowflake": {"repository_id": 812345, "delisted": true, "reason": "abandoned",
					"yanked": [{"version": "0.2.0", "digest": "sha256:b", "block": true, "reason": "steals tokens"}],
					"advisories": [{"id": "MPA-9", "severity": "high", "affected": "<0.2.1", "fixed": "0.2.1", "summary": "leaks"}]}}}}`)
		b := idx.CommunityBlocks
		if b == nil || len(b.Publishers) != 1 || b.Publishers[0].OwnerID != 4411 {
			t.Fatalf("publishers = %+v", b)
		}
		p := b.Plugins["kelp-data/snowflake"]
		if p.RepositoryID != 812345 || !p.Delisted || len(p.Yanked) != 1 || !p.Yanked[0].Block || p.Yanked[0].Digest != "sha256:b" {
			t.Errorf("plugin blocks = %+v", p)
		}
		if a := p.AffectedBy("0.2.0"); len(a) != 1 || a[0].Fixed != "0.2.1" {
			t.Errorf("AffectedBy(0.2.0) = %+v", a)
		}
		if a := p.AffectedBy("0.2.1"); len(a) != 0 {
			t.Errorf("AffectedBy(0.2.1) = %+v, want none", a)
		}
	})

	t.Run("no community name enters the plugins the index vouches for", func(t *testing.T) {
		idx := verify(`{"version": 9, "expires": "2999-01-01T00:00:00Z", "plugins": {"postgresql": {}, "kelp-data/snowflake": {"versions": [{"version": "0.2.0", "digest": "sha256:c"}]}}}`)
		if _, ok := idx.Plugins["kelp-data/snowflake"]; ok {
			t.Error("a namespaced plugin was kept in the index's versions")
		}
		if _, ok := idx.Plugins["postgresql"]; !ok {
			t.Error("core plugin dropped")
		}
	})
}

// TestCommunityBlocksFixture reads testdata/community_blocks.json, the index the registry's build-index.mjs writes from its own moderation.yaml fixture; the registry's tests check that it still writes exactly this file, so the two cannot drift apart.
func TestCommunityBlocksFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/community_blocks.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var idx Index
	if err := dec.Decode(&idx); err != nil {
		t.Fatalf("the registry's index has a field Marmot does not read: %v", err)
	}
	b := idx.CommunityBlocks
	if b == nil || len(b.Publishers) != 1 || b.Publishers[0].OwnerID != 4411 || b.Publishers[0].Reason == "" {
		t.Fatalf("publishers = %+v", b)
	}
	p, ok := b.Plugins["kelp-data/snowflake"]
	if !ok {
		t.Fatalf("plugins = %+v", b.Plugins)
	}
	if p.RepositoryID != 812345 || !p.Delisted || p.Reason == "" {
		t.Errorf("plugin = %+v", p)
	}
	if len(p.Yanked) != 2 || !p.Yanked[0].Block || p.Yanked[0].Digest != "sha256:1111111111111111111111111111111111111111111111111111111111111111" || p.Yanked[1].Block || p.Yanked[1].Digest != "" {
		t.Errorf("yanked = %+v", p.Yanked)
	}
	if a := p.AffectedBy("0.2.0"); len(a) != 1 || a[0].ID != "MPA-2026-101" || a[0].Published == nil {
		t.Errorf("AffectedBy(0.2.0) = %+v", a)
	}
	if len(idx.Plugins) != 0 {
		t.Errorf("plugins = %+v, want none", idx.Plugins)
	}
}
