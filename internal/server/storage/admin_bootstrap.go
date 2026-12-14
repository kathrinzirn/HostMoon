package storage

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hostmoon/pkg/model"
)

// EnsureAdminPassword 不覆盖已有认证方式，包括仅使用 Passkey 的管理员。
func (s *MetaStore) EnsureAdminPassword(dir, supplied string) (bool, string, error) {
	return s.installAdminPassword(dir, strings.TrimSpace(supplied), false)
}

// ForceResetAdminPassword 在紧急恢复时同步撤销旧会话和直连授权。
func (s *MetaStore) ForceResetAdminPassword(dir string) (string, error) {
	_, password, err := s.installAdminPassword(dir, "", true)
	return password, err
}

func (s *MetaStore) installAdminPassword(dir, password string, reset bool) (bool, string, error) {
	var revokes []model.DirectSSHRevokeOutbox
	// DisableAdminPassword 与本进程的重置互斥。回调需要读锁，须在解锁后派发。
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if len(revokes) > 0 {
			s.emitSSHRevokeQueued(revokes)
		}
	}()
	tx, err := s.db.Begin()
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()
	if !reset {
		var raw string
		err = tx.QueryRow("SELECT value_json FROM settings WHERE key='admin_auth'").Scan(&raw)
		if err == nil {
			var current adminCredential
			if err = json.Unmarshal([]byte(raw), &current); err != nil {
				return false, "", fmt.Errorf("read admin authentication: %w", err)
			}
			if current.PasswordDisabled || current.HashHex != "" {
				return false, "", nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, "", err
		}
	}
	generated := password == ""
	if generated {
		var entropy [16]byte
		if _, err = rand.Read(entropy[:]); err != nil {
			return false, "", err
		}
		password = "hm_" + hex.EncodeToString(entropy[:])
	}
	cred, err := newAdminCredential("admin", password)
	if err != nil {
		return false, "", err
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return false, "", err
	}
	if _, err = tx.Exec(`INSERT INTO settings(key,value_json,updated_at) VALUES('admin_auth',?,?)
 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json,updated_at=excluded.updated_at`, string(raw), s.nowRFC3339()); err != nil {
		return false, "", err
	}

	var pending []model.DirectSSHRevokeOutbox
	if reset {
		if pending, err = s.deleteAllWebSessionsTx(tx, "all_web_sessions_revoked"); err != nil {
			return false, "", err
		}
	}
	if generated {
		err = commitBootstrapFile(dir, password, tx.Commit)
	} else {
		err = tx.Commit()
	}
	if err != nil {
		return false, "", err
	}
	revokes = pending
	return generated, password, nil
}

// 先在同目录完成受限文件的写入、落盘和原子替换，再提交认证事务。
// 已有文件只保留临时硬链接以便失败时恢复，拒绝跟随软链接或覆盖目录。
func commitBootstrapFile(dir, password string, commit func() error) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("admin credential directory is empty")
	}
	dest := filepath.Join(dir, "bootstrap-admin.txt")
	f, err := os.CreateTemp(dir, ".bootstrap-admin-*")
	if err != nil {
		return fmt.Errorf("create admin credential file: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = io.WriteString(f, "username=admin\npassword="+password+"\n")
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write admin credential file: %w", err)
	}

	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	backup := ""
	if info, statErr := os.Lstat(dest); statErr == nil {
		if !info.Mode().IsRegular() {
			return errors.New("admin credential path must be a regular file")
		}
		backup = tmp + ".previous"
		if err = os.Link(dest, backup); err != nil {
			return fmt.Errorf("preserve admin credential file: %w", err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if err = os.Rename(tmp, dest); err != nil {
		if backup != "" {
			err = errors.Join(err, os.Remove(backup))
		}
		return fmt.Errorf("publish admin credential file: %w", err)
	}
	if err = directory.Sync(); err == nil {
		err = commit()
	}
	if err != nil {
		var restoreErr error
		if backup != "" {
			restoreErr = os.Rename(backup, dest)
		} else {
			restoreErr = os.Remove(dest)
		}
		return fmt.Errorf("commit admin credential: %w", errors.Join(err, restoreErr, directory.Sync()))
	}
	// 此时原凭据已失效，清除旧链接，不让清理失败触发再次重置。
	if backup != "" {
		_ = os.Remove(backup)
	}
	return nil
}
