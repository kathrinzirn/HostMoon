package pki

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cloudflare/circl/sign/mldsa/mldsa87"
)

// ControlGatewayURISAN 是控制面网关证书的权威角色 URI SAN，防止普通节点证书冒充控制面（P0-4c）。
const ControlGatewayURISAN = "hostmoon://control/gateway"

// PeerIdentity 表示通过 mTLS 客户端证书提取出的权威节点身份（绝不信任 CSR 自报 CN）。
type PeerIdentity struct {
	HostID         string
	InstallationID string
	CertSerial     string
	PubKeySHA256   string
}

// Authority 封装 HostMoon 的分级自签 PKI 与独立密钥域：
// 1. 离线 Root CA（可移除 root-ca.key 仅留在线中间 CA 运行）
// 2. 在线 Intermediate CA（签发服务端与节点 mTLS 证书）
// 3. 独立 Ed25519 RelayTicket 签名密钥（与 CA 分离）
// 4. 独立 Ed25519 Release 发布签名密钥（用于一键安装/自升级验签）
type Authority struct {
	mu sync.RWMutex

	dir           string
	rootCert      *x509.Certificate
	rootCertPEM   []byte
	rootPinSHA256 string

	interCert    *x509.Certificate
	interKey     *ecdsa.PrivateKey
	interCertPEM []byte

	serverCert tls.Certificate

	relaySignPriv   ed25519.PrivateKey
	relaySignPub    ed25519.PublicKey
	releaseSignPriv ed25519.PrivateKey
	releaseSignPub  ed25519.PublicKey

	// CNSA 2.0 NIST FIPS 204 独立 ML-DSA-87 签名密钥域（隧道频道绑定 / 中继票据 / 发布包签名）
	controlPQPriv *mldsa87.PrivateKey
	controlPQPub  *mldsa87.PublicKey
	relayPQPriv   *mldsa87.PrivateKey
	relayPQPub    *mldsa87.PublicKey
	releasePQPriv *mldsa87.PrivateKey
	releasePQPub  *mldsa87.PublicKey

	certPool *x509.CertPool
}

// LoadOrInit 从目录加载或首次初始化完整 PKI（支持后续移除 root-ca.key 离线保管）。
// 安全保证（A-08）：只有在目录完全不存在任何核心 PKI 文件时才执行首次初始化；
// 若已存在部分文件但缺少必需 CA 材料（root-ca.crt / intermediate-ca.crt / intermediate-ca.key），
// 立即返回明确错误 fail-fast，绝不静默重建覆盖整套 CA。
func LoadOrInit(dir string, serverHosts []string) (*Authority, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create pki dir: %w", err)
	}
	a := &Authority{dir: dir}

	rootCertPath := filepath.Join(dir, "root-ca.crt")
	rootKeyPath := filepath.Join(dir, "root-ca.key")
	interCertPath := filepath.Join(dir, "intermediate-ca.crt")
	interKeyPath := filepath.Join(dir, "intermediate-ca.key")
	serverCertPath := filepath.Join(dir, "server.crt")
	serverKeyPath := filepath.Join(dir, "server.key")
	relayKeyPath := filepath.Join(dir, "relay-ticket.ed25519.key")
	releaseKeyPath := filepath.Join(dir, "release-sign.ed25519.key")

	// 检测目录是否已包含任何核心 PKI 材料（包含历史或别称文件名）
	coreMarkers := []string{
		rootCertPath,
		rootKeyPath,
		interCertPath,
		interKeyPath,
		relayKeyPath,
		releaseKeyPath,
		filepath.Join(dir, "relay-sign.key"),
		filepath.Join(dir, "release-sign.key"),
		serverCertPath,
		serverKeyPath,
	}
	anyCoreExists := false
	for _, p := range coreMarkers {
		if fileExists(p) {
			anyCoreExists = true
			break
		}
	}

	// 1. Root CA & Intermediate CA
	if !anyCoreExists {
		rootCert, rootKey, rootPEM, err := generateCA("HostMoon Root CA", nil, nil, 10*365*24*time.Hour, 1)
		if err != nil {
			return nil, fmt.Errorf("generate root ca: %w", err)
		}
		if err := writeFileAtomic(rootCertPath, rootPEM, 0o644); err != nil {
			return nil, err
		}
		rootKeyPEM, err := marshalECKey(rootKey)
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(rootKeyPath, rootKeyPEM, 0o600); err != nil {
			return nil, err
		}

		interCert, interKey, interPEM, err := generateCA("HostMoon Intermediate CA", rootCert, rootKey, 5*365*24*time.Hour, 0)
		if err != nil {
			return nil, fmt.Errorf("generate intermediate ca: %w", err)
		}
		if err := writeFileAtomic(interCertPath, interPEM, 0o644); err != nil {
			return nil, err
		}
		interKeyPEM, err := marshalECKey(interKey)
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(interKeyPath, interKeyPEM, 0o600); err != nil {
			return nil, err
		}
		a.rootCert, a.rootCertPEM = rootCert, rootPEM
		a.interCert, a.interKey, a.interCertPEM = interCert, interKey, interPEM
	} else {
		// 已有 PKI 目录：严禁重建 CA，缺任一在线必需材料立刻 fail-fast（root-ca.key 可离线移除）
		var missing []string
		for _, req := range []struct {
			name string
			path string
		}{
			{"root-ca.crt", rootCertPath},
			{"intermediate-ca.crt", interCertPath},
			{"intermediate-ca.key", interKeyPath},
		} {
			if !fileExists(req.path) {
				missing = append(missing, req.name)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("incomplete PKI directory %q: missing required files [%s]; refusing to regenerate CA", dir, strings.Join(missing, ", "))
		}

		var err error
		a.rootCert, a.rootCertPEM, err = loadCertPEM(rootCertPath)
		if err != nil {
			return nil, fmt.Errorf("load root ca: %w", err)
		}
		a.interCert, a.interCertPEM, err = loadCertPEM(interCertPath)
		if err != nil {
			return nil, fmt.Errorf("load intermediate ca: %w", err)
		}
		a.interKey, err = loadECKeyPEM(interKeyPath)
		if err != nil {
			return nil, fmt.Errorf("load intermediate key: %w", err)
		}
		if err := a.interCert.CheckSignatureFrom(a.rootCert); err != nil {
			return nil, fmt.Errorf("intermediate CA is not signed by root CA: %w", err)
		}
		if !a.interKey.PublicKey.Equal(a.interCert.PublicKey) {
			return nil, errors.New("intermediate CA key does not match intermediate CA certificate")
		}
	}

	a.rootPinSHA256 = CertSHA256Hex(a.rootCert)
	a.certPool = x509.NewCertPool()
	a.certPool.AddCert(a.rootCert)
	a.certPool.AddCert(a.interCert)

	// 2. Server TLS 证书（若不存在、缺少控制面角色 URI SAN 或已过期，则由当前中间 CA 签发）
	needIssueServer := !fileExists(serverCertPath) || !fileExists(serverKeyPath)
	if !needIssueServer {
		if leaf, _, err := loadCertPEM(serverCertPath); err != nil || !HasControlGatewaySAN(leaf) || time.Now().UTC().After(leaf.NotAfter) || leaf.CheckSignatureFrom(a.interCert) != nil {
			needIssueServer = true
		}
	}
	if needIssueServer {
		certPEM, keyPEM, err := a.issueServerCert(serverHosts)
		if err != nil {
			return nil, fmt.Errorf("issue server cert: %w", err)
		}
		if err := writeFileAtomic(serverCertPath, certPEM, 0o644); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(serverKeyPath, keyPEM, 0o600); err != nil {
			return nil, err
		}
	}
	sc, err := tls.LoadX509KeyPair(serverCertPath, serverKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load server keypair: %w", err)
	}
	a.serverCert = sc

	// 3. 独立 Ed25519 密钥域（用于滚动升级过渡兼容）与 CNSA 2.0 独立 ML-DSA-87 密钥域（FIPS 204）
	a.relaySignPriv, a.relaySignPub, err = loadOrInitEd25519(relayKeyPath)
	if err != nil {
		return nil, fmt.Errorf("init relay signing key: %w", err)
	}
	a.releaseSignPriv, a.releaseSignPub, err = loadOrInitEd25519(releaseKeyPath)
	if err != nil {
		return nil, fmt.Errorf("init release signing key: %w", err)
	}
	a.controlPQPriv, a.controlPQPub, err = LoadOrInitMLDSA87(filepath.Join(dir, "control-auth.mldsa87.seed"))
	if err != nil {
		return nil, fmt.Errorf("init control ML-DSA-87 key: %w", err)
	}
	a.relayPQPriv, a.relayPQPub, err = LoadOrInitMLDSA87(filepath.Join(dir, "relay-ticket.mldsa87.seed"))
	if err != nil {
		return nil, fmt.Errorf("init relay ML-DSA-87 key: %w", err)
	}
	a.releasePQPriv, a.releasePQPub, err = LoadOrInitMLDSA87(filepath.Join(dir, "release-sign.mldsa87.seed"))
	if err != nil {
		return nil, fmt.Errorf("init release ML-DSA-87 key: %w", err)
	}
	return a, nil
}

// RootKeyOnline 返回离线根 CA 私钥（root-ca.key）当前是否在线存在于 PKI 目录中。
func (a *Authority) RootKeyOnline() bool {
	return fileExists(filepath.Join(a.dir, "root-ca.key"))
}

// RenewIntermediateWithRootKey 使用指定的离线根 CA 私钥重新签发 5 年有效期的中间 CA 证书。
// 若已有 intermediate-ca.key 则复用同一私钥，使已签发的存量节点证书链无缝延续有效；
// 若不存在 intermediate-ca.key 则生成新私钥并同时原子落盘。
func RenewIntermediateWithRootKey(pkiDir, rootKeyPath string) error {
	rootCertPath := filepath.Join(pkiDir, "root-ca.crt")
	if strings.TrimSpace(rootKeyPath) == "" {
		rootKeyPath = filepath.Join(pkiDir, "root-ca.key")
	}
	interCertPath := filepath.Join(pkiDir, "intermediate-ca.crt")
	interKeyPath := filepath.Join(pkiDir, "intermediate-ca.key")

	rootCert, _, err := loadCertPEM(rootCertPath)
	if err != nil {
		return fmt.Errorf("load root ca cert: %w", err)
	}
	rootKey, err := loadECKeyPEM(rootKeyPath)
	if err != nil {
		return fmt.Errorf("load root ca key: %w", err)
	}
	if !rootKey.PublicKey.Equal(rootCert.PublicKey) {
		return errors.New("root key does not match root-ca.crt public key")
	}

	var interKey *ecdsa.PrivateKey
	var generatedNewKey bool
	if fileExists(interKeyPath) {
		interKey, err = loadECKeyPEM(interKeyPath)
		if err != nil {
			return fmt.Errorf("load existing intermediate key: %w", err)
		}
	} else {
		interKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return fmt.Errorf("generate intermediate key: %w", err)
		}
		generatedNewKey = true
	}

	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "HostMoon Intermediate CA", Organization: []string{"HostMoon PKI"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(5 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, rootCert, &interKey.PublicKey, rootKey)
	if err != nil {
		return fmt.Errorf("sign renewed intermediate ca: %w", err)
	}
	interPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	if generatedNewKey {
		interKeyPEM, err := marshalECKey(interKey)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(interKeyPath, interKeyPEM, 0o600); err != nil {
			return err
		}
	}
	if err := writeFileAtomic(interCertPath, interPEM, 0o644); err != nil {
		return err
	}
	// 删除旧服务端证书链，确保下次启动立即附带续签后的新中间 CA 链
	_ = os.Remove(filepath.Join(pkiDir, "server.crt"))
	_ = os.Remove(filepath.Join(pkiDir, "server.key"))
	return nil
}

// ParseHostSAN 规范化服务端或节点 SAN 输入，支持纯 IPv4/IPv6、域名以及 host:port / [ipv6]:port 形式。
func ParseHostSAN(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// 纯 IP（含无方括号 IPv6 如 "::1" / "2001:db8::1"）直接返回
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	// 带端口形式（含 "[2001:db8::1]:18444"、"1.2.3.4:18444"、"host.example:18444"）
	if host, _, err := net.SplitHostPort(s); err == nil {
		host = strings.TrimSpace(host)
		if ip := net.ParseIP(host); ip != nil {
			return ip.String()
		}
		return host
	}
	// 无端口但带方括号的 IPv6（如 "[2001:db8::1]"）
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if ip := net.ParseIP(inner); ip != nil {
			return ip.String()
		}
		return inner
	}
	return s
}

// HasControlGatewaySAN 判断证书是否包含控制面网关角色 URI SAN（hostmoon://control/gateway）。
func HasControlGatewaySAN(cert *x509.Certificate) bool {
	if cert == nil {
		return false
	}
	for _, u := range cert.URIs {
		if u != nil && u.String() == ControlGatewayURISAN {
			return true
		}
	}
	return false
}

// VerifyControlServerCert 校验服务端叶子证书具备控制面网关角色 URI SAN，防止普通 Agent 证书冒充控制面。
func VerifyControlServerCert(cert *x509.Certificate) error {
	if !HasControlGatewaySAN(cert) {
		return fmt.Errorf("server certificate missing required URI SAN %q", ControlGatewayURISAN)
	}
	return nil
}

// CABundlePEM 返回根 CA + 中间 CA 拼接信任链，供节点信任控制面与对端节点。
func (a *Authority) CABundlePEM() []byte {
	out := make([]byte, 0, len(a.rootCertPEM)+len(a.interCertPEM)+2)
	out = append(out, a.rootCertPEM...)
	out = append(out, '\n')
	out = append(out, a.interCertPEM...)
	return out
}

// RootPinSHA256 返回根 CA 证书的 SHA-256 指纹（用于 --ca-pin 防首连 MITM）。
func (a *Authority) RootPinSHA256() string {
	return a.rootPinSHA256
}

// RelaySignPublicKeyBase64 返回供中继节点离线验证 RelayTicket 的公钥。
func (a *Authority) RelaySignPublicKeyBase64() string {
	return base64.StdEncoding.EncodeToString(a.relaySignPub)
}

// ReleaseSignPublicKeyBase64 返回供安装器/自升级验签的独立发布公钥。
func (a *Authority) ReleaseSignPublicKeyBase64() string {
	return base64.StdEncoding.EncodeToString(a.releaseSignPub)
}

// SignReleaseDigest 使用独立发布签名键对构建产物摘要签名。
func (a *Authority) SignReleaseDigest(msg []byte) string {
	sig := ed25519.Sign(a.releaseSignPriv, msg)
	return base64.StdEncoding.EncodeToString(sig)
}

// VerifyReleaseDigest 验签发布产物摘要。
func VerifyReleaseDigest(pubKeyB64 string, msg []byte, sigB64 string) bool {
	pub, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}

// SignAgentCSR 根据权威 hostID 与 installationID 签发节点双用途（ClientAuth + ServerAuth）证书。
// 绝不信任 CSR 自报的 Subject/SAN。
func (a *Authority) SignAgentCSR(csrPEM []byte, hostID, instID string, extraHosts []string, validDays int) (certChainPEM []byte, serialHex string, pubKeySHA string, expiresAt time.Time, err error) {
	block, _ := pem.Decode(csrPEM)
	if block == nil {
		return nil, "", "", time.Time{}, errors.New("invalid CSR PEM")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, "", "", time.Time{}, fmt.Errorf("parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, "", "", time.Time{}, fmt.Errorf("invalid CSR signature: %w", err)
	}

	if validDays <= 0 {
		validDays = 90
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	now := time.Now().UTC()
	expiresAt = now.Add(time.Duration(validDays) * 24 * time.Hour)

	uriSAN, _ := url.Parse(fmt.Sprintf("hostmoon://host/%s/inst/%s", hostID, instID))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   hostID,
			Organization: []string{"HostMoon Agent"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              expiresAt,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		URIs:                  []*url.URL{uriSAN},
		DNSNames:              []string{hostID, hostID + ".agent.hostmoon.internal"},
	}

	appendHostSANs(tmpl, extraHosts)

	a.mu.RLock()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.interCert, csr.PublicKey, a.interKey)
	interPEM := a.interCertPEM
	a.mu.RUnlock()
	if err != nil {
		return nil, "", "", time.Time{}, fmt.Errorf("sign agent cert: %w", err)
	}

	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	chain := append(leafPEM, interPEM...)
	pubDER, err := x509.MarshalPKIXPublicKey(csr.PublicKey)
	if err != nil {
		return nil, "", "", time.Time{}, err
	}
	sum := sha256.Sum256(pubDER)
	return chain, strings.ToLower(serial.Text(16)), hex.EncodeToString(sum[:]), expiresAt, nil
}

// GenerateAgentKeyAndCSR 在目标主机本地生成 ECDSA P-256 私钥与 CSR（私钥永不离开节点）。
func GenerateAgentKeyAndCSR(hostHint string) (privKeyPEM []byte, csrPEM []byte, pubKeySHA string, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, "", err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: hostHint},
	}, priv)
	if err != nil {
		return nil, nil, "", err
	}
	keyPEM, err := marshalECKey(priv)
	if err != nil {
		return nil, nil, "", err
	}
	csrPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, nil, "", err
	}
	sum := sha256.Sum256(pubDER)
	return keyPEM, csrPEM, hex.EncodeToString(sum[:]), nil
}

// PostQuantumCurvePreferences 严格遵循 CNSA 2.0 要求，仅允许 NIST FIPS 203 ML-KEM-1024 混合组（SecP384r1MLKEM1024）。
// 严禁包含 ML-KEM-768 或任何纯经典 ECDHE 曲线，从 TLS 1.3 握手层彻底禁止降级并抵御 HNDL（先截获后解密）威胁。
var PostQuantumCurvePreferences = []tls.CurveID{
	tls.SecP384r1MLKEM1024,
}

// IsPostQuantumCurve 严格判断实际协商的 TLS 1.3 密钥交换组是否满足 CNSA 2.0 ML-KEM-1024 标准。
func IsPostQuantumCurve(id tls.CurveID) bool {
	return id == tls.SecP384r1MLKEM1024
}

// VerifyPostQuantumTLS 在握手阶段强制断言连接使用 TLS 1.3 且协商了 CNSA 2.0 ML-KEM-1024 (SecP384r1MLKEM1024)。
func VerifyPostQuantumTLS(cs tls.ConnectionState) error {
	if cs.Version != tls.VersionTLS13 {
		return fmt.Errorf("CNSA 2.0 policy requires TLS 1.3, got 0x%04x", cs.Version)
	}
	if !IsPostQuantumCurve(cs.CurveID) {
		return fmt.Errorf("CNSA 2.0 ML-KEM-1024 (SecP384r1MLKEM1024) required, got %s (0x%04x)", cs.CurveID.String(), uint16(cs.CurveID))
	}
	return nil
}

// WrapVerifyConnectionWithPostQuantum 将自定义 VerifyConnection 与后量子强制校验串联，防止覆写回调时丢失防降级断言。
func WrapVerifyConnectionWithPostQuantum(next func(tls.ConnectionState) error) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if err := VerifyPostQuantumTLS(cs); err != nil {
			return err
		}
		if next != nil {
			return next(cs)
		}
		return nil
	}
}

// EnforcePostQuantumTLS 将任意 *tls.Config 收紧为强制 TLS 1.3 + 纯后量子混合密钥交换组，
// 并包装 VerifyConnection 实现配置层 + 握手层的双重防降级强制约束。
func EnforcePostQuantumTLS(cfg *tls.Config) *tls.Config {
	if cfg == nil {
		return nil
	}
	cfg.MinVersion = tls.VersionTLS13
	cfg.MaxVersion = tls.VersionTLS13
	cfg.CurvePreferences = append([]tls.CurveID(nil), PostQuantumCurvePreferences...)
	cfg.VerifyConnection = WrapVerifyConnectionWithPostQuantum(cfg.VerifyConnection)
	return cfg
}

// ServerTLSConfig 构造支持 ALPN 路由、强制后量子 TLS 1.3 与动态 mTLS 客户端验证的服务端 TLS 配置。
// 对于 bootstrap ALPN 允许匿名客户端（靠一次性 Token 认证），其他 ALPN 强制校验客户端证书。
func (a *Authority) ServerTLSConfig(alpnProtos []string, bootstrapALPN string, verifyPeer func(id PeerIdentity) error) *tls.Config {
	return EnforcePostQuantumTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{a.serverCert},
		ClientCAs:    a.certPool,
		ClientAuth:   tls.VerifyClientCertIfGiven,
		NextProtos:   alpnProtos,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.NegotiatedProtocol == bootstrapALPN {
				return nil
			}
			if len(cs.PeerCertificates) == 0 {
				return errors.New("client certificate required")
			}
			id, err := ExtractPeerIdentity(cs.PeerCertificates[0])
			if err != nil {
				return err
			}
			if verifyPeer != nil {
				return verifyPeer(id)
			}
			return nil
		},
	})
}

// BuildAgentTLSConfig 构造节点端强制后量子 mTLS 配置（用于连接控制面、连接中继 C 或作为入站监听）。
func BuildAgentTLSConfig(caBundlePEM, certChainPEM, privKeyPEM []byte, alpn []string, serverName string) (*tls.Config, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caBundlePEM) {
		return nil, errors.New("failed to parse CA bundle")
	}
	cert, err := tls.X509KeyPair(certChainPEM, privKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load agent keypair: %w", err)
	}
	return EnforcePostQuantumTLS(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ServerName:   serverName,
		NextProtos:   alpn,
	}), nil
}

// BuildBootstrapClientTLSConfig 构造首次注册专用强制后量子 TLS 配置：通过 Root CA SHA-256 Pin 锚定验证服务端防 MITM，
// 并核验对端叶子证书显式携带控制面角色 URI SAN（hostmoon://control/gateway），防止普通节点证书冒充控制面。
func BuildBootstrapClientTLSConfig(expectedRootPinSHA256 string, alpn string) *tls.Config {
	expected := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(expectedRootPinSHA256), "sha256:"))
	return EnforcePostQuantumTLS(&tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // 由 VerifyPeerCertificate 强制执行 CA Pin + 链验签 + 控制面角色 SAN 校验
		NextProtos:         []string{alpn},
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("server presented no certificates")
			}
			certs := make([]*x509.Certificate, 0, len(rawCerts))
			for _, raw := range rawCerts {
				c, err := x509.ParseCertificate(raw)
				if err != nil {
					return err
				}
				certs = append(certs, c)
			}
			if expected == "" {
				return errors.New("ca-pin is required for bootstrap")
			}
			// 验证证书链并比对根或中间证书 Pin
			roots := x509.NewCertPool()
			inters := x509.NewCertPool()
			matched := false
			for _, c := range certs {
				if CertSHA256Hex(c) == expected {
					matched = true
					roots.AddCert(c)
				} else if c.IsCA {
					inters.AddCert(c)
				}
			}
			if !matched {
				return fmt.Errorf("server CA pin mismatch (expected %s)", expected)
			}
			if _, err := certs[0].Verify(x509.VerifyOptions{
				Roots:         roots,
				Intermediates: inters,
				KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}); err != nil {
				return err
			}
			return VerifyControlServerCert(certs[0])
		},
	})
}

// ExtractPeerIdentity 从已通过 CA 验签的节点证书提取权威 hostID 与 installationID。
func ExtractPeerIdentity(cert *x509.Certificate) (PeerIdentity, error) {
	if cert == nil {
		return PeerIdentity{}, errors.New("nil certificate")
	}
	var hostID, instID string
	for _, u := range cert.URIs {
		if u.Scheme == "hostmoon" && u.Host == "host" {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) == 3 && parts[1] == "inst" {
				hostID = parts[0]
				instID = parts[2]
				break
			}
		}
	}
	if hostID == "" || instID == "" {
		return PeerIdentity{}, errors.New("certificate missing hostmoon URI SAN identity")
	}
	pubDER, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return PeerIdentity{}, err
	}
	sum := sha256.Sum256(pubDER)
	return PeerIdentity{
		HostID:         hostID,
		InstallationID: instID,
		CertSerial:     strings.ToLower(cert.SerialNumber.Text(16)),
		PubKeySHA256:   hex.EncodeToString(sum[:]),
	}, nil
}

func ed25519Sign(priv ed25519.PrivateKey, msg []byte) []byte {
	return ed25519.Sign(priv, msg)
}

// SignTicketPayload 使用独立 RelayTicket Ed25519 私钥签名任意结构体并返回 (payloadBytes, sigB64)。
func (a *Authority) SignTicketPayload(v any) ([]byte, string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	sig := ed25519.Sign(a.relaySignPriv, b)
	return b, base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyTicketPayload 在中继节点 C 上离线验签 RelayTicket。
func VerifyTicketPayload(pubKeyB64 string, payload []byte, sigB64 string) bool {
	pub, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

// CertSHA256Hex 计算单个 X.509 证书 DER 编码的 SHA-256 指纹。
func CertSHA256Hex(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

func (a *Authority) issueServerCert(hosts []string) ([]byte, []byte, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	controlURI, _ := url.Parse(ControlGatewayURISAN)
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "hostmoon-control",
			Organization: []string{"HostMoon Control Plane"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(3 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		URIs:                  []*url.URL{controlURI},
		DNSNames:              []string{"localhost", "hostmoon-server", "hostmoon-control"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	appendHostSANs(tmpl, hosts)

	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.interCert, &priv.PublicKey, a.interKey)
	if err != nil {
		return nil, nil, err
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	// 附带中间 CA 和根 CA，使客户端在 Bootstrap 阶段即可用 Root Pin 验证完整链
	chain := append(leafPEM, a.interCertPEM...)
	chain = append(chain, a.rootCertPEM...)
	keyPEM, err := marshalECKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return chain, keyPEM, nil
}

func appendHostSANs(tmpl *x509.Certificate, hosts []string) {
	seenDNS := make(map[string]struct{}, len(tmpl.DNSNames))
	for _, d := range tmpl.DNSNames {
		seenDNS[strings.ToLower(d)] = struct{}{}
	}
	seenIP := make(map[string]struct{}, len(tmpl.IPAddresses))
	for _, ip := range tmpl.IPAddresses {
		seenIP[ip.String()] = struct{}{}
	}
	for _, raw := range hosts {
		h := ParseHostSAN(raw)
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			key := ip.String()
			if _, ok := seenIP[key]; !ok {
				seenIP[key] = struct{}{}
				tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
			}
			continue
		}
		low := strings.ToLower(h)
		if _, ok := seenDNS[low]; !ok {
			seenDNS[low] = struct{}{}
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
}

func generateCA(cn string, parentCert *x509.Certificate, parentKey *ecdsa.PrivateKey, ttl time.Duration, maxPathLen int) (*x509.Certificate, *ecdsa.PrivateKey, []byte, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"HostMoon PKI"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(ttl),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            maxPathLen,
		MaxPathLenZero:        maxPathLen == 0,
	}
	signerCert := tmpl
	signerKey := priv
	if parentCert != nil && parentKey != nil {
		signerCert = parentCert
		signerKey = parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signerCert, &priv.PublicKey, signerKey)
	if err != nil {
		return nil, nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return cert, priv, pemBytes, nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

func marshalECKey(k *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

func loadCertPEM(path string) (*x509.Certificate, []byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, nil, fmt.Errorf("invalid cert PEM: %s", path)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	return c, b, err
}

func loadECKeyPEM(path string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("invalid key PEM: %s", path)
	}
	return x509.ParseECPrivateKey(block.Bytes)
}

func loadOrInitEd25519(path string) (ed25519.PrivateKey, ed25519.PublicKey, error) {
	if fileExists(path) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(dec) != ed25519.PrivateKeySize {
			return nil, nil, fmt.Errorf("invalid ed25519 key: %s", path)
		}
		priv := ed25519.PrivateKey(dec)
		return priv, priv.Public().(ed25519.PublicKey), nil
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	if err := writeFileAtomic(path, []byte(base64.StdEncoding.EncodeToString(priv)), 0o600); err != nil {
		return nil, nil, err
	}
	return priv, pub, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
