package domain

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"hostmoon/pkg/model"
)

const directSSHDefaultDialTime = 12 * time.Second

// BuildDirectSSHHostKeyCallback 构造严格防 MITM 的 Ed25519 主机公钥恒时核验回调。
func BuildDirectSSHHostKeyCallback(expectedPubB64, expectedFP string) (ssh.HostKeyCallback, error) {
	expectedPubB64 = strings.TrimSpace(expectedPubB64)
	expectedFP = strings.TrimSpace(expectedFP)
	if expectedPubB64 == "" && expectedFP == "" {
		return nil, errors.New("grant missing expected host public key and fingerprint")
	}
	var expectedRaw []byte
	if expectedPubB64 != "" {
		raw, err := base64.StdEncoding.DecodeString(expectedPubB64)
		if err != nil {
			return nil, fmt.Errorf("invalid grant host_pub_key: %w", err)
		}
		expectedRaw = raw
	}
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if len(expectedRaw) > 0 {
			got := key.Marshal()
			if subtle.ConstantTimeCompare(got, expectedRaw) != 1 {
				return fmt.Errorf("host key mismatch (expected fp=%s, got fp=%s)", expectedFP, ssh.FingerprintSHA256(key))
			}
		}
		if expectedFP != "" {
			gotFP := ssh.FingerprintSHA256(key)
			if subtle.ConstantTimeCompare([]byte(gotFP), []byte(expectedFP)) != 1 {
				return fmt.Errorf("host key fingerprint mismatch (expected=%s, got=%s)", expectedFP, gotFP)
			}
		}
		return nil
	}, nil
}

// DialDirectSSHGrant 使用一次性 DirectSSH Grant 按候选地址顺序建立严格锁定 Ed25519 主机公钥的 SSH 连接。
func DialDirectSSHGrant(ctx context.Context, grant *model.DirectSSHGrantResponse, clientVersion string, dialTimeout time.Duration) (*ssh.Client, string, error) {
	hkcb, err := BuildDirectSSHHostKeyCallback(grant.HostPubKey, grant.HostKeyFP)
	if err != nil {
		return nil, "", err
	}
	type addrItem struct {
		host string
		port int
	}
	seen := make(map[string]bool)
	var targets []addrItem
	addTarget := func(h string, p int) {
		h = strings.Trim(strings.TrimSpace(h), "[]")
		if h == "" {
			return
		}
		if p <= 0 {
			p = grant.Port
		}
		if p <= 0 || p > 65535 {
			return
		}
		hp := net.JoinHostPort(h, strconv.Itoa(p))
		if !seen[hp] {
			seen[hp] = true
			targets = append(targets, addrItem{host: h, port: p})
		}
	}
	for _, c := range grant.Candidates {
		addTarget(c.Addr, c.Port)
	}
	addTarget(grant.Addr, grant.Port)
	if len(targets) == 0 {
		return nil, "", errors.New("no reachable SSH address candidate available for host")
	}
	if strings.TrimSpace(clientVersion) == "" {
		clientVersion = "SSH-2.0-HostMoon"
	}
	if dialTimeout <= 0 {
		dialTimeout = directSSHDefaultDialTime
	}

	sshCfg := &ssh.ClientConfig{
		User:              grant.Username,
		HostKeyCallback:   hkcb,
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		ClientVersion:     clientVersion,
		Timeout:           dialTimeout,
	}
	dialer := &net.Dialer{Timeout: dialTimeout}
	var lastErr error
	for _, t := range targets {
		addr := net.JoinHostPort(t.host, strconv.Itoa(t.port))
		rawConn, derr := dialer.DialContext(ctx, "tcp", addr)
		if derr != nil {
			lastErr = fmt.Errorf("%s: %w", addr, derr)
			continue
		}
		if dl, ok := ctx.Deadline(); ok {
			_ = rawConn.SetDeadline(dl)
		} else {
			_ = rawConn.SetDeadline(time.Now().Add(dialTimeout))
		}
		cc, chans, reqs, herr := ssh.NewClientConn(rawConn, addr, sshCfg)
		if herr != nil {
			_ = rawConn.Close()
			lastErr = fmt.Errorf("%s: %w", addr, herr)
			if strings.Contains(herr.Error(), "host key") || strings.Contains(herr.Error(), "unable to authenticate") {
				break
			}
			continue
		}
		_ = rawConn.SetDeadline(time.Time{})
		return ssh.NewClient(cc, chans, reqs), addr, nil
	}
	return nil, "", fmt.Errorf("direct ssh dial failed: %w", lastErr)
}
