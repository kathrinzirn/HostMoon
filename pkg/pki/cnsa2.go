package pki

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa87"
)

const (
	// TLSExporterLabelCNSA2 用于基于 RFC 8446 Exporter 从 TLS 1.3 (ML-KEM-1024) 握手中导出 32B 会话绑定值，
	// 供控制面与 Agent 双向 ML-DSA-87 签名验证，彻底将后量子身份认证绑定到当前加密隧道。
	TLSExporterLabelCNSA2 = "EXPORTER-HostMoon-CNSA2-MLDSA87-v1"

	// NIST FIPS 204 独立域分隔上下文（Domain Separation Context），严禁跨用途重放 ML-DSA-87 签名。
	MLDSA87CtxChannelBinding = "hostmoon.cnsa2.channel-binding.v1"
	MLDSA87CtxRelayTicket    = "hostmoon.cnsa2.relay-ticket.v1"
	MLDSA87CtxReleaseDigest  = "hostmoon.cnsa2.release-digest.v1"

	pemTypeMLDSA87Seed = "ML-DSA-87 PRIVATE SEED"
)

// LoadOrInitMLDSA87 从指定路径加载或首次原子生成 FIPS 204 ML-DSA-87 密钥对（持久化 32B 种子，权限 0600）。
func LoadOrInitMLDSA87(path string) (*mldsa87.PrivateKey, *mldsa87.PublicKey, error) {
	if fileExists(path) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		block, _ := pem.Decode(raw)
		if block == nil || block.Type != pemTypeMLDSA87Seed || len(block.Bytes) != mldsa87.SeedSize {
			return nil, nil, fmt.Errorf("invalid ML-DSA-87 seed PEM: %s", path)
		}
		var seed [mldsa87.SeedSize]byte
		copy(seed[:], block.Bytes)
		pub, priv := mldsa87.NewKeyFromSeed(&seed)
		return priv, pub, nil
	}

	var seed [mldsa87.SeedSize]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, nil, fmt.Errorf("generate ML-DSA-87 seed: %w", err)
	}
	pub, priv := mldsa87.NewKeyFromSeed(&seed)
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  pemTypeMLDSA87Seed,
		Bytes: seed[:],
	})
	if err := writeFileAtomic(path, pemBytes, 0o600); err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

// EncodeMLDSA87PublicKey 将 ML-DSA-87 公钥编码为标准 Base64 字符串。
func EncodeMLDSA87PublicKey(pub *mldsa87.PublicKey) string {
	if pub == nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(pub.Bytes())
}

// ParseMLDSA87PublicKey 解析 Base64 编码的 ML-DSA-87 公钥并校验长度。
func ParseMLDSA87PublicKey(pubB64 string) (*mldsa87.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubB64))
	if err != nil {
		return nil, fmt.Errorf("decode ML-DSA-87 public key: %w", err)
	}
	if len(raw) != mldsa87.PublicKeySize {
		return nil, fmt.Errorf("invalid ML-DSA-87 public key size: got %d want %d", len(raw), mldsa87.PublicKeySize)
	}
	var pub mldsa87.PublicKey
	if err := pub.UnmarshalBinary(raw); err != nil {
		return nil, err
	}
	return &pub, nil
}

// SignMLDSA87Base64 使用 NIST FIPS 204 ML-DSA-87 + 独立域分隔上下文对消息签名，返回 Base64。
func SignMLDSA87Base64(priv *mldsa87.PrivateKey, domainCtx string, msg []byte) (string, error) {
	if priv == nil {
		return "", errors.New("ML-DSA-87 private key is nil")
	}
	sig := make([]byte, mldsa87.SignatureSize)
	if err := mldsa87.SignTo(priv, msg, []byte(domainCtx), true, sig); err != nil {
		return "", fmt.Errorf("ML-DSA-87 sign: %w", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyMLDSA87Base64 验签 Base64 编码的 NIST FIPS 204 ML-DSA-87 签名。
func VerifyMLDSA87Base64(pubB64, domainCtx string, msg []byte, sigB64 string) bool {
	pub, err := ParseMLDSA87PublicKey(pubB64)
	if err != nil {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != mldsa87.SignatureSize {
		return false
	}
	return mldsa87.Verify(pub, msg, []byte(domainCtx), sig)
}

// ExportTLSChannelBinding 校验连接满足 CNSA 2.0 TLS 1.3 + ML-KEM-1024，并导出 32B 会话绑定值。
func ExportTLSChannelBinding(cs tls.ConnectionState) ([]byte, error) {
	if err := VerifyPostQuantumTLS(cs); err != nil {
		return nil, err
	}
	return cs.ExportKeyingMaterial(TLSExporterLabelCNSA2, nil, 32)
}

// BuildChannelBindingPayload 构造带角色隔离（agent / control）的频道绑定待签消息，杜绝反射攻击。
func BuildChannelBindingPayload(role, hostID, instID string, binding []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("hostmoon-cnsa2-binding-v1|")
	buf.WriteString(role)
	buf.WriteByte('|')
	buf.WriteString(hostID)
	buf.WriteByte('|')
	buf.WriteString(instID)
	buf.WriteByte('|')
	buf.Write(binding)
	return buf.Bytes()
}

// ControlPQPublicKeyBase64 返回控制面用于隧道频道绑定认证的 ML-DSA-87 公钥。
func (a *Authority) ControlPQPublicKeyBase64() string {
	return EncodeMLDSA87PublicKey(a.controlPQPub)
}

// RelayPQPublicKeyBase64 返回用于中继票据离线验签的 ML-DSA-87 公钥。
func (a *Authority) RelayPQPublicKeyBase64() string {
	return EncodeMLDSA87PublicKey(a.relayPQPub)
}

// ReleasePQPublicKeyBase64 返回用于发行包/自升级验签的 ML-DSA-87 公钥。
func (a *Authority) ReleasePQPublicKeyBase64() string {
	return EncodeMLDSA87PublicKey(a.releasePQPub)
}

// SignControlChannelBinding 使用控制面 ML-DSA-87 私钥对指定 Agent 会话的 TLS 1.3 频道绑定值签发服务端证明。
func (a *Authority) SignControlChannelBinding(hostID, instID string, binding []byte) (string, error) {
	msg := BuildChannelBindingPayload("control", hostID, instID, binding)
	return SignMLDSA87Base64(a.controlPQPriv, MLDSA87CtxChannelBinding, msg)
}

// SignRelayTicketMLDSA87 使用独立中继 ML-DSA-87 私钥对票据载荷签名。
func (a *Authority) SignRelayTicketMLDSA87(payload []byte) (string, error) {
	return SignMLDSA87Base64(a.relayPQPriv, MLDSA87CtxRelayTicket, payload)
}

// VerifyRelayTicketMLDSA87 离线验签中继票据的 ML-DSA-87 签名。
func VerifyRelayTicketMLDSA87(pubB64 string, payload []byte, pqSigB64 string) bool {
	return VerifyMLDSA87Base64(pubB64, MLDSA87CtxRelayTicket, payload, pqSigB64)
}

// SignReleaseDigestMLDSA87 使用独立发布 ML-DSA-87 私钥对升级包摘要签名。
func (a *Authority) SignReleaseDigestMLDSA87(msg []byte) (string, error) {
	return SignMLDSA87Base64(a.releasePQPriv, MLDSA87CtxReleaseDigest, msg)
}

// VerifyReleaseDigestMLDSA87 验签升级包摘要的 ML-DSA-87 签名。
func VerifyReleaseDigestMLDSA87(pubB64 string, msg []byte, pqSigB64 string) bool {
	return VerifyMLDSA87Base64(pubB64, MLDSA87CtxReleaseDigest, msg, pqSigB64)
}

// SignTicketPayloadWithPQ 同时签发兼容 Ed25519 与 CNSA 2.0 ML-DSA-87 中继票据签名。
func (a *Authority) SignTicketPayloadWithPQ(v any) (payload []byte, edSigB64 string, pqSigB64 string, err error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, "", "", err
	}
	edSig := base64.StdEncoding.EncodeToString(ed25519Sign(a.relaySignPriv, b))
	pqSig, err := a.SignRelayTicketMLDSA87(b)
	if err != nil {
		return nil, "", "", err
	}
	return b, edSig, pqSig, nil
}
