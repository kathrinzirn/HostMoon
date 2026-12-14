package storage

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const sealedPrefix = "enc:v1:"

// Vault 使用独立于 SQLite 的 256-bit 主密钥（dataDir/vault.key, mode 0600）
// 对 DNS 服务商 API 密钥、ACME 账户私钥及受管证书私钥执行 AES-256-GCM 认证加密。
type Vault struct {
	aead cipher.AEAD
}

// OpenOrInitVault 加载或初始化 dataDir/vault.key（32 字节随机密钥，仅属主可读写）。
func OpenOrInitVault(dataDir string) (*Vault, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dataDir, "vault.key")
	raw, err := os.ReadFile(keyPath)
	var key []byte
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read vault.key: %w", err)
		}
		key = make([]byte, 32)
		if _, rerr := rand.Read(key); rerr != nil {
			return nil, fmt.Errorf("rand vault key: %w", rerr)
		}
		enc := base64.RawStdEncoding.EncodeToString(key) + "\n"
		tmp := keyPath + ".tmp"
		if werr := os.WriteFile(tmp, []byte(enc), 0o600); werr != nil {
			return nil, fmt.Errorf("write vault.key: %w", werr)
		}
		if rerr := os.Rename(tmp, keyPath); rerr != nil {
			_ = os.Remove(tmp)
			return nil, fmt.Errorf("commit vault.key: %w", rerr)
		}
	} else {
		s := strings.TrimSpace(string(raw))
		if len(raw) == 32 {
			key = raw
		} else {
			dec, derr := base64.RawStdEncoding.DecodeString(s)
			if derr != nil {
				dec, derr = base64.StdEncoding.DecodeString(s)
			}
			if derr != nil || len(dec) != 32 {
				return nil, errors.New("invalid vault.key format (expected 32-byte key)")
			}
			key = dec
		}
		_ = os.Chmod(keyPath, 0o600)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Vault{aead: aead}, nil
}

// SealString 使用 AES-256-GCM 加密明文，AAD 绑定记录实体上下文防止跨行替换。
func (v *Vault) SealString(aad, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if v == nil || v.aead == nil {
		return "", errors.New("vault not initialized")
	}
	nonce := make([]byte, v.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := v.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(ct), nil
}

// OpenString 解密经 SealString 加密的字符串。
func (v *Vault) OpenString(aad, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !strings.HasPrefix(sealed, sealedPrefix) {
		return "", errors.New("unexpected unencrypted vault payload")
	}
	if v == nil || v.aead == nil {
		return "", errors.New("vault not initialized")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(sealed, sealedPrefix))
	if err != nil {
		return "", fmt.Errorf("decode vault payload: %w", err)
	}
	ns := v.aead.NonceSize()
	if len(raw) < ns+v.aead.Overhead() {
		return "", errors.New("truncated vault payload")
	}
	pt, err := v.aead.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return "", fmt.Errorf("decrypt vault payload: %w", err)
	}
	return string(pt), nil
}
