package directssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"

	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/model"
)

const hostKeyFileName = "ssh_host_ed25519.key"

// HostKey 持有 Agent 持久化在本地的独立 Ed25519 SSH 主机密钥对。
type HostKey struct {
	Signer      ssh.Signer
	PubKeyBlob  string // 规范化无注释 base64 wire blob
	Fingerprint string // SHA256:<base64>
}

// LoadOrCreateHostKey 从 dataDir 加载持久化 Ed25519 主机私钥；不存在时生成并以 0600 权限原子落盘。
// 若文件已存在但损坏或非 Ed25519 私钥，直接返回错误，绝不静默换钥。
func LoadOrCreateHostKey(dataDir string) (*HostKey, error) {
	if dataDir == "" {
		return nil, errors.New("directssh: dataDir is required for host key")
	}
	keyPath := filepath.Join(dataDir, hostKeyFileName)
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		return parseEd25519HostKeyPEM(raw)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("directssh: read host key %s: %w", keyPath, err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("directssh: generate ed25519 host key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("directssh: marshal host key: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	})
	if err := lifecycle.WriteFileAtomic(keyPath, pemBytes, 0o600); err != nil {
		return nil, fmt.Errorf("directssh: persist host key %s: %w", keyPath, err)
	}
	return buildHostKey(priv)
}

func parseEd25519HostKeyPEM(pemBytes []byte) (*HostKey, error) {
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, errors.New("directssh: invalid host key PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("directssh: parse host key PKCS8: %w", err)
	}
	priv, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("directssh: host key must be ed25519, got %T", parsed)
	}
	return buildHostKey(priv)
}

func buildHostKey(priv ed25519.PrivateKey) (*HostKey, error) {
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, fmt.Errorf("directssh: build ssh signer: %w", err)
	}
	pubLine := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	blob, fp, err := model.NormalizeSSHEd25519PubKey(pubLine)
	if err != nil {
		return nil, fmt.Errorf("directssh: normalize host public key: %w", err)
	}
	return &HostKey{
		Signer:      signer,
		PubKeyBlob:  blob,
		Fingerprint: fp,
	}, nil
}
