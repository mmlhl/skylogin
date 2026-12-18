package release

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestEmbeddedTrustedRootLoads(t *testing.T) {
	tr, err := parseTrustedRootJSONL(embeddedTrustedRoot)
	if err != nil {
		t.Fatalf("parseTrustedRootJSONL failed: %v", err)
	}
	if len(tr.tlogs) < 2 {
		t.Fatalf("expected >= 2 Rekor tlogs in trusted_root.jsonl, got %d", len(tr.tlogs))
	}
	if len(tr.tsaCerts) < 2 {
		t.Fatalf("expected >= 2 TSA certs in trusted_root.jsonl, got %d", len(tr.tsaCerts))
	}
}

func makeSyntheticFulcioEnv(t *testing.T, repoURI, workflowURI, commitSHA string, notBefore, notAfter time.Time) (*parsedTrustedRoot, *ecdsa.PrivateKey, []byte) {
	t.Helper()

	rootKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-fulcio-root"},
		NotBefore:             notBefore.Add(-time.Hour),
		NotAfter:              notAfter.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mustUTF8 := func(s string) []byte {
		b, err := asn1.MarshalWithParams(s, "utf8")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	sanURL, _ := url.Parse(workflowURI)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "test-fulcio-leaf"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		URIs:         []*url.URL{sanURL},
		ExtraExtensions: []pkix.Extension{
			{Id: oidFulcioIssuerV2, Value: mustUTF8("https://token.actions.githubusercontent.com")},
			{Id: oidFulcioBuildSignerURI, Value: mustUTF8(workflowURI)},
			{Id: oidFulcioSourceRepoURI, Value: mustUTF8(repoURI)},
			{Id: oidFulcioSourceRepoDigest, Value: mustUTF8(commitSHA)},
			{Id: oidFulcioRunInvocationURI, Value: mustUTF8(repoURI + "/actions/runs/12345")},
		},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, rootCert, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}

	tr := &parsedTrustedRoot{
		fulcioRoots:         x509.NewCertPool(),
		fulcioIntermediates: x509.NewCertPool(),
		tsaRoots:            x509.NewCertPool(),
		tsaIntermediates:    x509.NewCertPool(),
		tlogs:               make(map[string]trustedTLog),
	}
	tr.fulcioRoots.AddCert(rootCert)
	return tr, leafKey, leafDER
}

func makeDSSEForArtifact(t *testing.T, leafKey *ecdsa.PrivateKey, artifactSHA string) (payloadBytes, sigBytes []byte) {
	t.Helper()
	stmt := map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": []map[string]any{
			{"name": "skylogin-v1.9.1.exe", "digest": map[string]string{"sha256": artifactSHA}},
		},
	}
	payloadBytes, err := json.Marshal(stmt)
	if err != nil {
		t.Fatal(err)
	}
	pae := dssePAE("application/vnd.in-toto+json", payloadBytes)
	h := sha256.Sum256(pae)
	sigBytes, err = ecdsa.SignASN1(rand.Reader, leafKey, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return payloadBytes, sigBytes
}

func TestVerifySigstoreBundle_RekorV1SET(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	repoURL := "https://github.com/mmlhl/skylogin"
	workflowURI := repoURL + "/.github/workflows/build.yml@refs/tags/v1.9.1"
	commitSHA := "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"
	artifactSHA := strings.Repeat("ab", 32)

	tr, leafKey, leafDER := makeSyntheticFulcioEnv(t, repoURL, workflowURI, commitSHA, now.Add(-2*time.Minute), now.Add(8*time.Minute))

	// 合成 Rekor v1 ECDSA 密钥
	rekorKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rekorPubDER, _ := x509.MarshalPKIXPublicKey(&rekorKey.PublicKey)
	logID := sha256.Sum256(rekorPubDER)
	logIDHex := hex.EncodeToString(logID[:])
	tr.tlogs[logIDHex] = trustedTLog{baseURL: "https://rekor.example", keyID: logID[:], pubKey: &rekorKey.PublicKey}

	payloadBytes, sigBytes := makeDSSEForArtifact(t, leafKey, artifactSHA)
	payloadHash := sha256.Sum256(payloadBytes)
	rekorBody, _ := json.Marshal(map[string]any{
		"kind": "dsse",
		"spec": map[string]any{
			"payloadHash": map[string]string{"algorithm": "sha256", "value": hex.EncodeToString(payloadHash[:])},
			"signatures":  []map[string]string{{"signature": base64.StdEncoding.EncodeToString(sigBytes)}},
		},
	})
	rekorBodyB64 := base64.StdEncoding.EncodeToString(rekorBody)
	integratedTime := now.Unix()
	logIndex := int64(42)
	setPayload := fmt.Sprintf(`{"body":%q,"integratedTime":%d,"logID":%q,"logIndex":%d}`, rekorBodyB64, integratedTime, logIDHex, logIndex)
	setHash := sha256.Sum256([]byte(setPayload))
	setSig, err := ecdsa.SignASN1(rand.Reader, rekorKey, setHash[:])
	if err != nil {
		t.Fatal(err)
	}

	bundleDoc := map[string]any{
		"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"verificationMaterial": map[string]any{
			"certificate": map[string]string{"rawBytes": base64.StdEncoding.EncodeToString(leafDER)},
			"tlogEntries": []map[string]any{
				{
					"logIndex":          "42",
					"integratedTime":    fmt.Sprintf("%d", integratedTime),
					"logId":             map[string]string{"keyId": base64.StdEncoding.EncodeToString(logID[:])},
					"canonicalizedBody": rekorBodyB64,
					"inclusionPromise":  map[string]string{"signedEntryTimestamp": base64.StdEncoding.EncodeToString(setSig)},
				},
			},
		},
		"dsseEnvelope": map[string]any{
			"payloadType": "application/vnd.in-toto+json",
			"payload":     base64.StdEncoding.EncodeToString(payloadBytes),
			"signatures":  []map[string]string{{"sig": base64.StdEncoding.EncodeToString(sigBytes)}},
		},
	}
	bundleJSON, _ := json.Marshal(bundleDoc)

	att, err := verifySigstoreBundle(tr, bundleJSON, artifactSHA, repoURL, ".github/workflows/build.yml")
	if err != nil {
		t.Fatalf("expected valid Rekor v1 SET bundle to pass, got: %v", err)
	}
	if att.CommitSHA != commitSHA || att.Workflow != workflowURI {
		t.Fatalf("unexpected verified attestation: %+v", att)
	}

	// 篡改制品摘要应拒绝
	if _, err := verifySigstoreBundle(tr, bundleJSON, strings.Repeat("cd", 32), repoURL, ".github/workflows/build.yml"); err == nil {
		t.Fatal("expected tampered artifact SHA-256 to fail")
	}
	// 仓库不匹配应拒绝
	if _, err := verifySigstoreBundle(tr, bundleJSON, artifactSHA, "https://github.com/other/fork", ".github/workflows/build.yml"); err == nil {
		t.Fatal("expected mismatched repo to fail")
	}
}

func TestVerifySigstoreBundle_RekorV2CheckpointMerkle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	repoURL := "https://github.com/mmlhl/skylogin"
	workflowURI := repoURL + "/.github/workflows/build.yml@refs/tags/v1.9.1"
	commitSHA := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	artifactSHA := strings.Repeat("ef", 32)

	tr, leafKey, leafDER := makeSyntheticFulcioEnv(t, repoURL, workflowURI, commitSHA, now.Add(-1*time.Minute), now.Add(9*time.Minute))

	// 合成 Rekor v2 Ed25519 密钥
	rekorPub, rekorPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rekorPubDER, _ := x509.MarshalPKIXPublicKey(rekorPub)
	logID := sha256.Sum256(rekorPubDER)
	logIDHex := hex.EncodeToString(logID[:])
	tr.tlogs[logIDHex] = trustedTLog{baseURL: "https://log2025.example", keyID: logID[:], pubKey: rekorPub}

	payloadBytes, sigBytes := makeDSSEForArtifact(t, leafKey, artifactSHA)
	payloadHash := sha256.Sum256(payloadBytes)
	rekorBody, _ := json.Marshal(map[string]any{
		"spec": map[string]any{
			"dsseV002": map[string]any{
				"payloadHash": map[string]string{"digest": base64.StdEncoding.EncodeToString(payloadHash[:])},
				"signatures":  []map[string]string{{"content": base64.StdEncoding.EncodeToString(sigBytes)}},
			},
		},
	})
	rekorBodyB64 := base64.StdEncoding.EncodeToString(rekorBody)

	// 构造 2 叶子 Merkle 树（index=0, treeSize=2）
	leaf0 := sha256.Sum256(append([]byte{0x00}, rekorBody...))
	sibling := sha256.Sum256([]byte("other-leaf"))
	rootHash := hashChildren(leaf0[:], sibling[:])

	noteBody := fmt.Sprintf("log2025.example\n2\n%s\n", base64.StdEncoding.EncodeToString(rootHash))
	noteSig := ed25519.Sign(rekorPriv, []byte(noteBody))
	sigWithHint := append([]byte{1, 2, 3, 4}, noteSig...)
	checkpointEnv := fmt.Sprintf("%s\n— log2025.example %s\n", noteBody, base64.StdEncoding.EncodeToString(sigWithHint))

	bundleDoc := map[string]any{
		"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
		"verificationMaterial": map[string]any{
			"certificate": map[string]string{"rawBytes": base64.StdEncoding.EncodeToString(leafDER)},
			"tlogEntries": []map[string]any{
				{
					"logIndex":          "0",
					"logId":             map[string]string{"keyId": base64.StdEncoding.EncodeToString(logID[:])},
					"canonicalizedBody": rekorBodyB64,
					"inclusionProof": map[string]any{
						"logIndex":   "0",
						"treeSize":   "2",
						"rootHash":   base64.StdEncoding.EncodeToString(rootHash),
						"hashes":     []string{base64.StdEncoding.EncodeToString(sibling[:])},
						"checkpoint": map[string]string{"envelope": checkpointEnv},
					},
				},
			},
		},
		"dsseEnvelope": map[string]any{
			"payloadType": "application/vnd.in-toto+json",
			"payload":     base64.StdEncoding.EncodeToString(payloadBytes),
			"signatures":  []map[string]string{{"sig": base64.StdEncoding.EncodeToString(sigBytes)}},
		},
	}
	bundleJSON, _ := json.Marshal(bundleDoc)

	att, err := verifySigstoreBundle(tr, bundleJSON, artifactSHA, repoURL, ".github/workflows/build.yml")
	if err != nil {
		t.Fatalf("expected valid Rekor v2 checkpoint+merkle bundle to pass, got: %v", err)
	}
	if att.CommitSHA != commitSHA {
		t.Fatalf("unexpected commitSHA: %s", att.CommitSHA)
	}
}

func TestVerifyRealGitHubSampleIfPresent(t *testing.T) {
	samplePath := os.Getenv("SKYLOGIN_TEST_SAMPLE_BUNDLE")
	sampleSHA := os.Getenv("SKYLOGIN_TEST_SAMPLE_SHA")
	sampleRepo := os.Getenv("SKYLOGIN_TEST_SAMPLE_REPO")
	if samplePath == "" || sampleSHA == "" || sampleRepo == "" {
		t.Skip("optional live GitHub attestation verification skipped")
	}
	b, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := parseTrustedRootJSONL(embeddedTrustedRoot)
	if err != nil {
		t.Fatal(err)
	}
	att, err := verifySigstoreBundle(tr, b, sampleSHA, "https://github.com/"+sampleRepo, "")
	if err != nil {
		t.Fatalf("real GitHub attestation failed verification: %v", err)
	}
	t.Logf("LIVE GITHUB ATTESTATION VERIFIED! repo=%s workflow=%s commit=%s run=%s", att.RepoURI, att.Workflow, att.CommitSHA, att.RunURL)
}
