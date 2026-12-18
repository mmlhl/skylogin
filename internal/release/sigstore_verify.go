package release

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// ── Sigstore Trusted Root（trusted_root.jsonl）结构 ──────────────────

type parsedTrustedRoot struct {
	fulcioRoots         *x509.CertPool
	fulcioIntermediates *x509.CertPool
	tsaRoots            *x509.CertPool
	tsaIntermediates    *x509.CertPool
	tsaCerts            []*x509.Certificate
	tlogs               map[string]trustedTLog
}

type trustedTLog struct {
	baseURL string
	keyID   []byte
	pubKey  crypto.PublicKey
}

type rawTrustedRootDoc struct {
	TLogs []struct {
		BaseURL   string `json:"baseUrl"`
		PublicKey struct {
			RawBytes string `json:"rawBytes"`
		} `json:"publicKey"`
		LogID struct {
			KeyID string `json:"keyId"`
		} `json:"logId"`
	} `json:"tlogs"`
	CertificateAuthorities []struct {
		URI       string `json:"uri"`
		CertChain struct {
			Certificates []struct {
				RawBytes string `json:"rawBytes"`
			} `json:"certificates"`
		} `json:"certChain"`
	} `json:"certificateAuthorities"`
	TimestampAuthorities []struct {
		URI       string `json:"uri"`
		CertChain struct {
			Certificates []struct {
				RawBytes string `json:"rawBytes"`
			} `json:"certificates"`
		} `json:"certChain"`
	} `json:"timestampAuthorities"`
}

func parseTrustedRootJSONL(data []byte) (*parsedTrustedRoot, error) {
	tr := &parsedTrustedRoot{
		fulcioRoots:         x509.NewCertPool(),
		fulcioIntermediates: x509.NewCertPool(),
		tsaRoots:            x509.NewCertPool(),
		tsaIntermediates:    x509.NewCertPool(),
		tlogs:               make(map[string]trustedTLog),
	}

	var parsedAny bool
	for _, rawLine := range bytes.Split(data, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var doc rawTrustedRootDoc
		if err := json.Unmarshal(line, &doc); err != nil {
			return nil, fmt.Errorf("解析 trusted_root 失败: %w", err)
		}
		parsedAny = true

		for _, ca := range doc.CertificateAuthorities {
			for _, certEntry := range ca.CertChain.Certificates {
				der, err := base64.StdEncoding.DecodeString(certEntry.RawBytes)
				if err != nil {
					continue
				}
				c, err := x509.ParseCertificate(der)
				if err != nil {
					continue
				}
				if isSelfSignedCert(c) {
					tr.fulcioRoots.AddCert(c)
				} else {
					tr.fulcioIntermediates.AddCert(c)
				}
			}
		}

		for _, tsa := range doc.TimestampAuthorities {
			for _, certEntry := range tsa.CertChain.Certificates {
				der, err := base64.StdEncoding.DecodeString(certEntry.RawBytes)
				if err != nil {
					continue
				}
				c, err := x509.ParseCertificate(der)
				if err != nil {
					continue
				}
				tr.tsaCerts = append(tr.tsaCerts, c)
				if isSelfSignedCert(c) {
					tr.tsaRoots.AddCert(c)
				} else if c.IsCA {
					tr.tsaIntermediates.AddCert(c)
				}
			}
		}

		for _, tl := range doc.TLogs {
			pubDER, err := base64.StdEncoding.DecodeString(tl.PublicKey.RawBytes)
			if err != nil {
				continue
			}
			pub, err := x509.ParsePKIXPublicKey(pubDER)
			if err != nil {
				continue
			}
			keyID, err := base64.StdEncoding.DecodeString(tl.LogID.KeyID)
			if err != nil || len(keyID) == 0 {
				h := sha256.Sum256(pubDER)
				keyID = h[:]
			}
			tr.tlogs[hex.EncodeToString(keyID)] = trustedTLog{
				baseURL: tl.BaseURL,
				keyID:   keyID,
				pubKey:  pub,
			}
		}
	}

	if !parsedAny {
		return nil, errors.New("trusted_root 内容为空")
	}
	return tr, nil
}

func isSelfSignedCert(c *x509.Certificate) bool {
	if !bytes.Equal(c.RawIssuer, c.RawSubject) {
		return false
	}
	return c.CheckSignatureFrom(c) == nil
}

// ── Sigstore Bundle v0.2 / v0.3 JSON 结构 ────────────────────────────

type sigstoreBundle struct {
	MediaType            string `json:"mediaType"`
	VerificationMaterial struct {
		Certificate *struct {
			RawBytes string `json:"rawBytes"`
		} `json:"certificate"`
		X509CertificateChain *struct {
			Certificates []struct {
				RawBytes string `json:"rawBytes"`
			} `json:"certificates"`
		} `json:"x509CertificateChain"`
		TLogEntries []sigstoreTLogEntry `json:"tlogEntries"`
		Timestamp   *struct {
			RFC3161Timestamps []struct {
				SignedTimestamp string `json:"signedTimestamp"`
			} `json:"rfc3161Timestamps"`
		} `json:"timestampVerificationData"`
	} `json:"verificationMaterial"`
	DSSEEnvelope *struct {
		PayloadType string `json:"payloadType"`
		Payload     string `json:"payload"`
		Signatures  []struct {
			Sig   string `json:"sig"`
			KeyID string `json:"keyid"`
		} `json:"signatures"`
	} `json:"dsseEnvelope"`
}

type sigstoreTLogEntry struct {
	LogIndex          json.RawMessage `json:"logIndex"`
	IntegratedTime    json.RawMessage `json:"integratedTime"`
	CanonicalizedBody string          `json:"canonicalizedBody"`
	LogID             struct {
		KeyID string `json:"keyId"`
	} `json:"logId"`
	InclusionPromise *struct {
		SignedEntryTimestamp string `json:"signedEntryTimestamp"`
	} `json:"inclusionPromise"`
	InclusionProof *struct {
		LogIndex   json.RawMessage `json:"logIndex"`
		TreeSize   json.RawMessage `json:"treeSize"`
		RootHash   string          `json:"rootHash"`
		Hashes     []string        `json:"hashes"`
		Checkpoint *struct {
			Envelope string `json:"envelope"`
		} `json:"checkpoint"`
	} `json:"inclusionProof"`
}

type inTotoStatement struct {
	Type          string `json:"_type"`
	PredicateType string `json:"predicateType"`
	Subject       []struct {
		Name   string            `json:"name"`
		Digest map[string]string `json:"digest"`
	} `json:"subject"`
}

// ── 核心离线校验入口 ────────────────────────────────────────────────

type verifiedAttestation struct {
	CommitSHA string
	Workflow  string
	RunURL    string
	RepoURI   string
}

func verifySigstoreBundle(tr *parsedTrustedRoot, bundleJSON []byte, artifactSHA256Hex string, trustedRepoURL string, trustedWorkflowPath string) (*verifiedAttestation, error) {
	// 兼容单对象 JSON 与 JSONL（取首条非空行）
	raw := bytes.TrimSpace(bundleJSON)
	if idx := bytes.IndexByte(raw, '\n'); idx >= 0 && !bytes.HasPrefix(raw, []byte("{\n")) && !bytes.HasPrefix(raw, []byte("{\r\n")) {
		first := bytes.TrimSpace(raw[:idx])
		if len(first) > 0 && first[0] == '{' {
			raw = first
		}
	}

	var b sigstoreBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("解析构建证明 JSON 失败: %w", err)
	}
	if b.DSSEEnvelope == nil || len(b.DSSEEnvelope.Signatures) == 0 {
		return nil, errors.New("构建证明缺少 DSSE 签名信封")
	}

	// 1. 提取叶子证书（兼容 v0.3 certificate 与 v0.2 x509CertificateChain）
	leafCert, extraIntermediates, err := extractBundleCerts(&b)
	if err != nil {
		return nil, err
	}

	// 2. 验证 DSSE PAE 签名
	payloadBytes, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
	if err != nil {
		return nil, fmt.Errorf("解码 DSSE payload 失败: %w", err)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Signatures[0].Sig)
	if err != nil {
		return nil, fmt.Errorf("解码 DSSE 签名失败: %w", err)
	}
	pae := dssePAE(b.DSSEEnvelope.PayloadType, payloadBytes)
	if err := verifyPublicKeySignature(leafCert.PublicKey, pae, sigBytes); err != nil {
		return nil, fmt.Errorf("DSSE 签名验证失败: %w", err)
	}

	// 3. 验证 in-toto Statement 与制品 SHA-256 摘要
	if b.DSSEEnvelope.PayloadType != "application/vnd.in-toto+json" {
		return nil, fmt.Errorf("不支持的 DSSE payloadType: %s", b.DSSEEnvelope.PayloadType)
	}
	var stmt inTotoStatement
	if err := json.Unmarshal(payloadBytes, &stmt); err != nil {
		return nil, fmt.Errorf("解析 in-toto 声明失败: %w", err)
	}
	matchedDigest := false
	for _, subj := range stmt.Subject {
		if strings.EqualFold(strings.TrimSpace(subj.Digest["sha256"]), artifactSHA256Hex) {
			matchedDigest = true
			break
		}
	}
	if !matchedDigest {
		return nil, errors.New("制品 SHA-256 与构建证明中的 subject 摘要不匹配")
	}

	// 4. 验证可信时间戳 / 透明日志证明（支持 RFC 3161 TSA、Rekor v1 SET、Rekor v1/v2 C2SP Checkpoint + Merkle）
	signedAt, err := verifyTrustedTimestamp(tr, &b, leafCert, payloadBytes, sigBytes)
	if err != nil {
		return nil, fmt.Errorf("可信时间戳/透明日志验证失败: %w", err)
	}
	if signedAt.Before(leafCert.NotBefore) || signedAt.After(leafCert.NotAfter) {
		return nil, fmt.Errorf("签发时间 %s 超出 Fulcio 证书有效期 [%s, %s]",
			signedAt.UTC().Format(time.RFC3339),
			leafCert.NotBefore.UTC().Format(time.RFC3339),
			leafCert.NotAfter.UTC().Format(time.RFC3339))
	}

	// 5. 验证 Fulcio X.509 证书链
	intermediates := tr.fulcioIntermediates.Clone()
	for _, c := range extraIntermediates {
		intermediates.AddCert(c)
	}
	if _, err := leafCert.Verify(x509.VerifyOptions{
		Roots:         tr.fulcioRoots,
		Intermediates: intermediates,
		CurrentTime:   signedAt,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}); err != nil {
		return nil, fmt.Errorf("Fulcio 证书链验证失败: %w", err)
	}

	// 6. 验证 Fulcio GitHub OIDC 扩展身份（Issuer / 仓库 URI / 工作流路径）
	ext := parseFulcioExtensions(leafCert)
	if !strings.EqualFold(ext.Issuer, "https://token.actions.githubusercontent.com") {
		return nil, fmt.Errorf("OIDC 签发者不匹配: %q", ext.Issuer)
	}
	repoURI := ext.SourceRepositoryURI
	if repoURI == "" && ext.LegacyRepository != "" {
		repoURI = "https://github.com/" + strings.TrimPrefix(ext.LegacyRepository, "/")
	}
	if !strings.EqualFold(strings.TrimRight(repoURI, "/"), strings.TrimRight(trustedRepoURL, "/")) {
		return nil, fmt.Errorf("构建来源仓库不匹配: 实际 %q，期望 %q", repoURI, trustedRepoURL)
	}

	signerURI := ext.BuildSignerURI
	if signerURI == "" && len(leafCert.URIs) > 0 {
		signerURI = leafCert.URIs[0].String()
	}
	wf := strings.TrimPrefix(strings.TrimSpace(trustedWorkflowPath), "/")
	expectedPrefix := strings.TrimRight(trustedRepoURL, "/") + "/"
	if wf != "" {
		expectedPrefix += wf + "@"
	}
	if !strings.HasPrefix(strings.ToLower(signerURI), strings.ToLower(expectedPrefix)) {
		return nil, fmt.Errorf("构建工作流身份不匹配: 实际 %q，期望前缀 %q", signerURI, expectedPrefix)
	}

	commitSHA := ext.SourceRepositoryDigest
	if commitSHA == "" {
		commitSHA = ext.LegacyWorkflowSHA
	}
	return &verifiedAttestation{
		CommitSHA: commitSHA,
		Workflow:  signerURI,
		RunURL:    ext.RunInvocationURI,
		RepoURI:   repoURI,
	}, nil
}

func extractBundleCerts(b *sigstoreBundle) (*x509.Certificate, []*x509.Certificate, error) {
	if b.VerificationMaterial.Certificate != nil && b.VerificationMaterial.Certificate.RawBytes != "" {
		der, err := base64.StdEncoding.DecodeString(b.VerificationMaterial.Certificate.RawBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("解码叶子证书失败: %w", err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, fmt.Errorf("解析叶子证书失败: %w", err)
		}
		return leaf, nil, nil
	}
	if b.VerificationMaterial.X509CertificateChain != nil && len(b.VerificationMaterial.X509CertificateChain.Certificates) > 0 {
		certs := b.VerificationMaterial.X509CertificateChain.Certificates
		var parsed []*x509.Certificate
		for _, item := range certs {
			der, err := base64.StdEncoding.DecodeString(item.RawBytes)
			if err != nil {
				return nil, nil, fmt.Errorf("解码证书链失败: %w", err)
			}
			c, err := x509.ParseCertificate(der)
			if err != nil {
				return nil, nil, fmt.Errorf("解析证书链失败: %w", err)
			}
			parsed = append(parsed, c)
		}
		return parsed[0], parsed[1:], nil
	}
	return nil, nil, errors.New("构建证明缺少签名证书")
}

func dssePAE(payloadType string, payload []byte) []byte {
	header := fmt.Sprintf("DSSEv1 %d %s %d ", len(payloadType), payloadType, len(payload))
	out := make([]byte, len(header)+len(payload))
	copy(out, header)
	copy(out[len(header):], payload)
	return out
}

func verifyPublicKeySignature(pub crypto.PublicKey, msg, sig []byte) error {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		var digest []byte
		switch k.Curve {
		case elliptic.P384():
			h := sha512.Sum384(msg)
			digest = h[:]
		case elliptic.P521():
			h := sha512.Sum512(msg)
			digest = h[:]
		default:
			h := sha256.Sum256(msg)
			digest = h[:]
		}
		if !ecdsa.VerifyASN1(k, digest, sig) {
			return errors.New("ECDSA 验签失败")
		}
		return nil
	case ed25519.PublicKey:
		if !ed25519.Verify(k, msg, sig) {
			return errors.New("Ed25519 验签失败")
		}
		return nil
	case *rsa.PublicKey:
		h256 := sha256.Sum256(msg)
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, h256[:], sig) == nil {
			return nil
		}
		h384 := sha512.Sum384(msg)
		if rsa.VerifyPKCS1v15(k, crypto.SHA384, h384[:], sig) == nil {
			return nil
		}
		h512 := sha512.Sum512(msg)
		if rsa.VerifyPKCS1v15(k, crypto.SHA512, h512[:], sig) == nil {
			return nil
		}
		return errors.New("RSA 验签失败")
	default:
		return fmt.Errorf("不支持的公钥算法: %T", pub)
	}
}

func verifySignatureWithHash(pub crypto.PublicKey, hashAlg crypto.Hash, msg, sig []byte) error {
	if k, ok := pub.(ed25519.PublicKey); ok {
		if !ed25519.Verify(k, msg, sig) {
			return errors.New("Ed25519 验签失败")
		}
		return nil
	}
	digest, err := computeHash(hashAlg, msg)
	if err != nil {
		return err
	}
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if !ecdsa.VerifyASN1(k, digest, sig) {
			return errors.New("ECDSA 验签失败")
		}
		return nil
	case *rsa.PublicKey:
		if err := rsa.VerifyPKCS1v15(k, hashAlg, digest, sig); err != nil {
			return fmt.Errorf("RSA 验签失败: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("不支持的公钥算法: %T", pub)
	}
}

func computeHash(alg crypto.Hash, data []byte) ([]byte, error) {
	var h hash.Hash
	switch alg {
	case crypto.SHA256:
		h = sha256.New()
	case crypto.SHA384:
		h = sha512.New384()
	case crypto.SHA512:
		h = sha512.New()
	default:
		return nil, fmt.Errorf("不支持的摘要算法: %v", alg)
	}
	h.Write(data)
	return h.Sum(nil), nil
}

// ── 可信时间戳验证（RFC 3161 TSA / Rekor v1 SET / Rekor C2SP Checkpoint）──

func verifyTrustedTimestamp(tr *parsedTrustedRoot, b *sigstoreBundle, leafCert *x509.Certificate, payloadBytes, dsseSigBytes []byte) (time.Time, error) {
	var errs []string

	// 1. 优先尝试 RFC 3161 TSA 时间戳（GitHub 自有 Fulcio + TSA 签发格式）
	if b.VerificationMaterial.Timestamp != nil {
		for _, ts := range b.VerificationMaterial.Timestamp.RFC3161Timestamps {
			if strings.TrimSpace(ts.SignedTimestamp) == "" {
				continue
			}
			der, err := base64.StdEncoding.DecodeString(ts.SignedTimestamp)
			if err != nil {
				errs = append(errs, "解码 RFC3161 失败: "+err.Error())
				continue
			}
			t, err := verifyRFC3161Timestamp(tr, der, dsseSigBytes)
			if err == nil {
				return t, nil
			}
			errs = append(errs, "RFC3161: "+err.Error())
		}
	}

	// 2. 尝试 Rekor 透明日志条目（Sigstore Public Good Rekor v1 SET 或 Rekor v2 Checkpoint + Merkle）
	for _, entry := range b.VerificationMaterial.TLogEntries {
		t, err := verifyTLogEntry(tr, &entry, leafCert, payloadBytes, dsseSigBytes)
		if err == nil {
			return t, nil
		}
		errs = append(errs, "Rekor: "+err.Error())
	}

	if len(errs) == 0 {
		return time.Time{}, errors.New("构建证明既不包含 RFC 3161 时间戳也不包含 Rekor 透明日志记录")
	}
	return time.Time{}, errors.New(strings.Join(errs, "; "))
}

// ── Rekor 透明日志校验（SET + C2SP Signed Checkpoint + RFC 6962 Merkle）──

func verifyTLogEntry(tr *parsedTrustedRoot, entry *sigstoreTLogEntry, leafCert *x509.Certificate, payloadBytes, dsseSigBytes []byte) (time.Time, error) {
	keyIDBytes, err := base64.StdEncoding.DecodeString(entry.LogID.KeyID)
	if err != nil || len(keyIDBytes) == 0 {
		return time.Time{}, errors.New("缺少 Rekor logId")
	}
	logIDHex := hex.EncodeToString(keyIDBytes)
	tlog, ok := tr.tlogs[logIDHex]
	if !ok {
		return time.Time{}, fmt.Errorf("未受信任的 Rekor 日志 ID: %s", logIDHex)
	}

	bodyBytes, err := base64.StdEncoding.DecodeString(entry.CanonicalizedBody)
	if err != nil {
		return time.Time{}, fmt.Errorf("解码 canonicalizedBody 失败: %w", err)
	}
	if err := verifyTLogBodyMatchesDSSE(bodyBytes, payloadBytes, dsseSigBytes); err != nil {
		return time.Time{}, err
	}

	logIndex, err := parseJSONInt64(entry.LogIndex)
	if err != nil && entry.InclusionProof != nil {
		logIndex, err = parseJSONInt64(entry.InclusionProof.LogIndex)
	}
	if err != nil {
		return time.Time{}, errors.New("无效的 logIndex")
	}
	integratedTime, _ := parseJSONInt64(entry.IntegratedTime)

	verified := false

	// 方式 A：Rekor v1 SignedEntryTimestamp (SET)
	if entry.InclusionPromise != nil && entry.InclusionPromise.SignedEntryTimestamp != "" && integratedTime > 0 {
		setSig, err := base64.StdEncoding.DecodeString(entry.InclusionPromise.SignedEntryTimestamp)
		if err == nil {
			// RFC 8785 规范键序：body, integratedTime, logID, logIndex
			setPayload := fmt.Sprintf(`{"body":%q,"integratedTime":%d,"logID":%q,"logIndex":%d}`,
				entry.CanonicalizedBody, integratedTime, logIDHex, logIndex)
			if verifyPublicKeySignature(tlog.pubKey, []byte(setPayload), setSig) == nil {
				verified = true
			}
		}
	}

	// 方式 B：C2SP Signed Checkpoint + RFC 6962 Merkle Inclusion Proof
	if !verified && entry.InclusionProof != nil && entry.InclusionProof.Checkpoint != nil {
		if err := verifyCheckpointAndMerkle(tlog, entry.InclusionProof, bodyBytes); err == nil {
			verified = true
		} else {
			return time.Time{}, err
		}
	}

	if !verified {
		return time.Time{}, errors.New("Rekor SET 与 Checkpoint 均未验证通过")
	}
	if integratedTime > 0 {
		return time.Unix(integratedTime, 0).UTC(), nil
	}
	// Rekor v2 条目不含 integratedTime 时，以日志包含证明作为签发存在证明，使用证书生效时刻校验证书链
	return leafCert.NotBefore.Add(time.Second), nil
}

func verifyTLogBodyMatchesDSSE(bodyBytes, payloadBytes, dsseSigBytes []byte) error {
	payloadHash := sha256.Sum256(payloadBytes)
	payloadHashHex := hex.EncodeToString(payloadHash[:])
	payloadHashB64 := base64.StdEncoding.EncodeToString(payloadHash[:])
	sigB64 := base64.StdEncoding.EncodeToString(dsseSigBytes)
	doubleSigB64 := base64.StdEncoding.EncodeToString([]byte(sigB64))

	bodyStr := string(bodyBytes)
	hasPayloadHash := strings.Contains(strings.ToLower(bodyStr), payloadHashHex) || strings.Contains(bodyStr, payloadHashB64)
	hasSig := strings.Contains(bodyStr, sigB64) || strings.Contains(bodyStr, doubleSigB64)
	if !hasPayloadHash || !hasSig {
		return errors.New("Rekor 日志条目内容与当前 DSSE 签名不匹配")
	}
	return nil
}

func verifyCheckpointAndMerkle(tlog trustedTLog, proof *struct {
	LogIndex   json.RawMessage `json:"logIndex"`
	TreeSize   json.RawMessage `json:"treeSize"`
	RootHash   string          `json:"rootHash"`
	Hashes     []string        `json:"hashes"`
	Checkpoint *struct {
		Envelope string `json:"envelope"`
	} `json:"checkpoint"`
}, bodyBytes []byte) error {
	env := proof.Checkpoint.Envelope
	sep := strings.Index(env, "\n\n")
	if sep < 0 {
		return errors.New("无效的 C2SP checkpoint 格式")
	}
	noteBody := env[:sep+1] // 包含末尾单个换行符
	sigSection := env[sep+2:]

	noteLines := strings.Split(strings.TrimSuffix(noteBody, "\n"), "\n")
	if len(noteLines) < 3 {
		return errors.New("C2SP checkpoint 正文行数不足")
	}
	treeSize, err := parseJSONInt64(proof.TreeSize)
	if err != nil || treeSize <= 0 {
		return errors.New("无效的 treeSize")
	}
	noteTreeSize, err := strconv.ParseInt(strings.TrimSpace(noteLines[1]), 10, 64)
	if err != nil || noteTreeSize != treeSize {
		return errors.New("checkpoint treeSize 与 inclusionProof 不一致")
	}
	rootHash, err := base64.StdEncoding.DecodeString(proof.RootHash)
	if err != nil {
		return errors.New("解码 rootHash 失败")
	}
	noteRootHash, err := base64.StdEncoding.DecodeString(strings.TrimSpace(noteLines[2]))
	if err != nil || !bytes.Equal(rootHash, noteRootHash) {
		return errors.New("checkpoint rootHash 与 inclusionProof 不一致")
	}

	// 验证 C2SP 签名行（格式："— <signerName> <base64(4字节keyHint || sig)>"）
	sigVerified := false
	for _, line := range strings.Split(sigSection, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "— ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		rawSig, err := base64.StdEncoding.DecodeString(fields[len(fields)-1])
		if err != nil || len(rawSig) <= 4 {
			continue
		}
		if verifyPublicKeySignature(tlog.pubKey, []byte(noteBody), rawSig[4:]) == nil {
			sigVerified = true
			break
		}
	}
	if !sigVerified {
		return errors.New("C2SP checkpoint 签名验证失败")
	}

	// 验证 RFC 6962 Merkle Inclusion Proof
	logIndex, err := parseJSONInt64(proof.LogIndex)
	if err != nil || logIndex < 0 || logIndex >= treeSize {
		return errors.New("无效的 Merkle logIndex")
	}
	hashes := make([][]byte, 0, len(proof.Hashes))
	for _, hStr := range proof.Hashes {
		hb, err := base64.StdEncoding.DecodeString(hStr)
		if err != nil || len(hb) != sha256.Size {
			return errors.New("无效的 Merkle 兄弟节点哈希")
		}
		hashes = append(hashes, hb)
	}
	leafBuf := make([]byte, 1+len(bodyBytes))
	leafBuf[0] = 0x00
	copy(leafBuf[1:], bodyBytes)
	leafHash := sha256.Sum256(leafBuf)

	computedRoot, err := computeMerkleInclusionRoot(uint64(logIndex), uint64(treeSize), leafHash[:], hashes)
	if err != nil {
		return err
	}
	if !bytes.Equal(computedRoot, rootHash) {
		return errors.New("Merkle 包含证明根哈希不匹配")
	}
	return nil
}

func computeMerkleInclusionRoot(index, size uint64, leafHash []byte, proof [][]byte) ([]byte, error) {
	if index >= size {
		return nil, errors.New("Merkle 索引越界")
	}
	inner, border := decompInclProof(index, size)
	if len(proof) != inner+border {
		return nil, fmt.Errorf("Merkle 证明长度不匹配: 实际 %d，期望 %d", len(proof), inner+border)
	}
	res := chainInner(leafHash, proof[:inner], index)
	res = chainBorderRight(res, proof[inner:])
	return res, nil
}

func decompInclProof(index, size uint64) (int, int) {
	inner := bitsLen64(index ^ (size - 1))
	border := bitsOnesCount64(index >> uint(inner))
	return inner, border
}

func chainInner(seed []byte, proof [][]byte, index uint64) []byte {
	cur := seed
	for i, h := range proof {
		if (index>>uint(i))&1 == 0 {
			cur = hashChildren(cur, h)
		} else {
			cur = hashChildren(h, cur)
		}
	}
	return cur
}

func chainBorderRight(seed []byte, proof [][]byte) []byte {
	cur := seed
	for _, h := range proof {
		cur = hashChildren(h, cur)
	}
	return cur
}

func hashChildren(left, right []byte) []byte {
	h := sha256.New()
	h.Write([]byte{0x01})
	h.Write(left)
	h.Write(right)
	return h.Sum(nil)
}

func bitsLen64(x uint64) int {
	n := 0
	for x > 0 {
		n++
		x >>= 1
	}
	return n
}

func bitsOnesCount64(x uint64) int {
	n := 0
	for x > 0 {
		n += int(x & 1)
		x >>= 1
	}
	return n
}

func parseJSONInt64(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	s = strings.Trim(s, `"`)
	if s == "" || s == "null" {
		return 0, errors.New("empty int")
	}
	return strconv.ParseInt(s, 10, 64)
}

// ── RFC 3161 TimeStampToken (CMS SignedData) 纯标准库校验 ─────────────

var (
	oidSignedData         = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidTSTInfo            = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 1, 4}
	oidMessageDigestAttr  = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 4}
	oidSHA256             = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidSHA384             = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidSHA512             = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 3}
)

type cmsContentInfo struct {
	ContentType asn1.ObjectIdentifier
	Content     asn1.RawValue `asn1:"explicit,tag:0"`
}

type cmsSignedData struct {
	Version          int
	DigestAlgorithms asn1.RawValue
	EncapContentInfo struct {
		ContentType asn1.ObjectIdentifier
		Content     asn1.RawValue `asn1:"explicit,optional,tag:0"`
	}
	Certificates asn1.RawValue   `asn1:"optional,tag:0"`
	CRLs         asn1.RawValue   `asn1:"optional,tag:1"`
	SignerInfos  []cmsSignerInfo `asn1:"set"`
}

type cmsSignerInfo struct {
	Version            int
	SID                asn1.RawValue
	DigestAlgorithm    cmsAlgID
	SignedAttrs        asn1.RawValue `asn1:"optional,tag:0"`
	SignatureAlgorithm cmsAlgID
	Signature          []byte
}

type cmsAlgID struct {
	Algorithm  asn1.ObjectIdentifier
	Parameters asn1.RawValue `asn1:"optional"`
}

type cmsIssuerAndSerial struct {
	Issuer       asn1.RawValue
	SerialNumber *big.Int
}

type cmsAttribute struct {
	Type   asn1.ObjectIdentifier
	Values asn1.RawValue `asn1:"set"`
}

type rfc3161TSTInfo struct {
	Version        int
	Policy         asn1.ObjectIdentifier
	MessageImprint struct {
		HashAlgorithm cmsAlgID
		HashedMessage []byte
	}
	SerialNumber *big.Int
	GenTime      time.Time
}

func oidToHash(oid asn1.ObjectIdentifier) (crypto.Hash, error) {
	switch {
	case oid.Equal(oidSHA256):
		return crypto.SHA256, nil
	case oid.Equal(oidSHA384):
		return crypto.SHA384, nil
	case oid.Equal(oidSHA512):
		return crypto.SHA512, nil
	default:
		return 0, fmt.Errorf("不支持的摘要 OID: %v", oid)
	}
}

type rfc3161TimeStampResp struct {
	Status         asn1.RawValue
	TimeStampToken cmsContentInfo `asn1:"optional"`
}

func verifyRFC3161Timestamp(tr *parsedTrustedRoot, tokenDER []byte, dsseSigBytes []byte) (time.Time, error) {
	var ci cmsContentInfo
	if _, err := asn1.Unmarshal(tokenDER, &ci); err != nil {
		// Sigstore Bundle 中的 rfc3161Timestamps.signedTimestamp 为完整 RFC 3161 TimeStampResp（PKIStatusInfo + TimeStampToken）
		var resp rfc3161TimeStampResp
		if _, err2 := asn1.Unmarshal(tokenDER, &resp); err2 != nil || len(resp.TimeStampToken.ContentType) == 0 {
			return time.Time{}, fmt.Errorf("解析 CMS ContentInfo 失败: %w", err)
		}
		ci = resp.TimeStampToken
	}
	if !ci.ContentType.Equal(oidSignedData) {
		return time.Time{}, errors.New("CMS 类型不是 SignedData")
	}

	var sd cmsSignedData
	if _, err := asn1.Unmarshal(ci.Content.Bytes, &sd); err != nil {
		return time.Time{}, fmt.Errorf("解析 CMS SignedData 失败: %w", err)
	}
	if !sd.EncapContentInfo.ContentType.Equal(oidTSTInfo) {
		return time.Time{}, errors.New("内嵌内容不是 TSTInfo")
	}
	var tstDER []byte
	if _, err := asn1.Unmarshal(sd.EncapContentInfo.Content.Bytes, &tstDER); err != nil {
		return time.Time{}, fmt.Errorf("提取 TSTInfo 字节失败: %w", err)
	}

	var tst rfc3161TSTInfo
	if _, err := asn1.Unmarshal(tstDER, &tst); err != nil {
		return time.Time{}, fmt.Errorf("解析 TSTInfo 失败: %w", err)
	}
	imprintAlg, err := oidToHash(tst.MessageImprint.HashAlgorithm.Algorithm)
	if err != nil {
		return time.Time{}, err
	}
	expectedImprint, err := computeHash(imprintAlg, dsseSigBytes)
	if err != nil {
		return time.Time{}, err
	}
	if !bytes.Equal(expectedImprint, tst.MessageImprint.HashedMessage) {
		return time.Time{}, errors.New("RFC 3161 时间戳摘要与 DSSE 签名不匹配")
	}

	// 收集内嵌证书与 trusted_root 中的 TSA 证书
	tsaIntermediates := tr.tsaIntermediates.Clone()
	var candidates []*x509.Certificate
	if len(sd.Certificates.Bytes) > 0 {
		rest := sd.Certificates.Bytes
		for len(rest) > 0 {
			var rawCert asn1.RawValue
			var parseErr error
			rest, parseErr = asn1.Unmarshal(rest, &rawCert)
			if parseErr != nil {
				break
			}
			if c, err := x509.ParseCertificate(rawCert.FullBytes); err == nil {
				candidates = append(candidates, c)
				if c.IsCA {
					tsaIntermediates.AddCert(c)
				}
			}
		}
	}
	candidates = append(candidates, tr.tsaCerts...)

	if len(sd.SignerInfos) == 0 {
		return time.Time{}, errors.New("CMS SignedData 缺少 SignerInfo")
	}
	si := sd.SignerInfos[0]
	digestAlg, err := oidToHash(si.DigestAlgorithm.Algorithm)
	if err != nil {
		return time.Time{}, err
	}

	// 准备待验签字节（CMS 规范：有 SignedAttrs 时需校验 messageDigest 并将隐式 [0] 改写为 SET 0x31）
	var toVerify []byte
	if len(si.SignedAttrs.FullBytes) > 0 {
		tstHash, err := computeHash(digestAlg, tstDER)
		if err != nil {
			return time.Time{}, err
		}
		if err := verifySignedAttrsMessageDigest(si.SignedAttrs.Bytes, tstHash); err != nil {
			return time.Time{}, err
		}
		retagged := make([]byte, len(si.SignedAttrs.FullBytes))
		copy(retagged, si.SignedAttrs.FullBytes)
		retagged[0] = 0x31 // IMPLICIT [0] (0xA0) -> SET OF (0x31)
		toVerify = retagged
	} else {
		toVerify = tstDER
	}

	// 匹配并验证签名者 TSA 证书及其信任链
	matchedCerts := filterTSASigners(candidates, si.SID)
	if len(matchedCerts) == 0 {
		matchedCerts = candidates
	}
	var lastErr error
	for _, cert := range matchedCerts {
		if err := verifySignatureWithHash(cert.PublicKey, digestAlg, toVerify, si.Signature); err != nil {
			lastErr = err
			continue
		}
		if _, err := cert.Verify(x509.VerifyOptions{
			Roots:         tr.tsaRoots,
			Intermediates: tsaIntermediates,
			CurrentTime:   tst.GenTime,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping},
		}); err != nil {
			lastErr = err
			continue
		}
		return tst.GenTime.UTC(), nil
	}
	if lastErr != nil {
		return time.Time{}, fmt.Errorf("TSA 证书或签名验证失败: %w", lastErr)
	}
	return time.Time{}, errors.New("未找到匹配的受信任 TSA 证书")
}

func verifySignedAttrsMessageDigest(attrsBytes []byte, expectedDigest []byte) error {
	rest := attrsBytes
	for len(rest) > 0 {
		var attr cmsAttribute
		var err error
		rest, err = asn1.Unmarshal(rest, &attr)
		if err != nil {
			return fmt.Errorf("解析 SignedAttrs 失败: %w", err)
		}
		if attr.Type.Equal(oidMessageDigestAttr) {
			var md []byte
			if _, err := asn1.Unmarshal(attr.Values.Bytes, &md); err != nil {
				return fmt.Errorf("解析 messageDigest 属性失败: %w", err)
			}
			if !bytes.Equal(md, expectedDigest) {
				return errors.New("CMS messageDigest 与 TSTInfo 摘要不一致")
			}
			return nil
		}
	}
	return errors.New("SignedAttrs 缺少 messageDigest 属性")
}

func filterTSASigners(certs []*x509.Certificate, sid asn1.RawValue) []*x509.Certificate {
	var matched []*x509.Certificate
	if sid.Class == asn1.ClassContextSpecific && sid.Tag == 0 {
		// SubjectKeyIdentifier
		ski := sid.Bytes
		for _, c := range certs {
			if bytes.Equal(c.SubjectKeyId, ski) {
				matched = append(matched, c)
			}
		}
		return matched
	}
	var ias cmsIssuerAndSerial
	if _, err := asn1.Unmarshal(sid.FullBytes, &ias); err == nil && ias.SerialNumber != nil {
		for _, c := range certs {
			if c.SerialNumber != nil && c.SerialNumber.Cmp(ias.SerialNumber) == 0 && bytes.Equal(c.RawIssuer, ias.Issuer.FullBytes) {
				matched = append(matched, c)
			}
		}
	}
	return matched
}

// ── Fulcio OIDC X.509 扩展解析 ───────────────────────────────────────

type fulcioExtensions struct {
	Issuer                 string
	BuildSignerURI         string
	SourceRepositoryURI    string
	SourceRepositoryDigest string
	RunInvocationURI       string
	LegacyWorkflowSHA      string
	LegacyRepository       string
}

var (
	oidFulcioIssuerV1         = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 1}
	oidFulcioWorkflowSHAV1    = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 3}
	oidFulcioRepositoryV1     = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 5}
	oidFulcioIssuerV2         = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 8}
	oidFulcioBuildSignerURI   = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 9}
	oidFulcioSourceRepoURI    = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 12}
	oidFulcioSourceRepoDigest = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 13}
	oidFulcioRunInvocationURI = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 21}
)

func parseFulcioExtensions(cert *x509.Certificate) fulcioExtensions {
	var out fulcioExtensions
	for _, ext := range cert.Extensions {
		switch {
		case ext.Id.Equal(oidFulcioIssuerV2):
			out.Issuer = decodeFulcioString(ext.Value)
		case ext.Id.Equal(oidFulcioIssuerV1):
			if out.Issuer == "" {
				out.Issuer = string(ext.Value)
			}
		case ext.Id.Equal(oidFulcioBuildSignerURI):
			out.BuildSignerURI = decodeFulcioString(ext.Value)
		case ext.Id.Equal(oidFulcioSourceRepoURI):
			out.SourceRepositoryURI = decodeFulcioString(ext.Value)
		case ext.Id.Equal(oidFulcioSourceRepoDigest):
			out.SourceRepositoryDigest = decodeFulcioString(ext.Value)
		case ext.Id.Equal(oidFulcioRunInvocationURI):
			out.RunInvocationURI = decodeFulcioString(ext.Value)
		case ext.Id.Equal(oidFulcioWorkflowSHAV1):
			out.LegacyWorkflowSHA = string(ext.Value)
		case ext.Id.Equal(oidFulcioRepositoryV1):
			out.LegacyRepository = string(ext.Value)
		}
	}
	return out
}

func decodeFulcioString(raw []byte) string {
	var s string
	if _, err := asn1.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}
