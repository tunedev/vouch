package signer

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// EnrollWindow is how long an enrollment token is valid and how long an inactive passkey is kept.
const EnrollWindow = 10 * time.Minute

// RP is the WebAuthn relying party the registry's passkeys are bound to.
type RP struct {
	ID     string `json:"rp_id"`
	Origin string `json:"origin"`
}

// Passkey is an enrolled credential; only an active one can ack.
type Passkey struct {
	webauthn.Credential
	Label   string    `json:"label"`
	AddedAt time.Time `json:"added_at"`
	Active  bool      `json:"active"`
}

type passkeyMeta struct {
	Label   string    `json:"label"`
	AddedAt time.Time `json:"added_at"`
	Active  bool      `json:"active"`
}

// UnmarshalJSON decodes the credential and the registry fields, which the embedded Credential's own
// UnmarshalJSON would otherwise drop.
func (p *Passkey) UnmarshalJSON(data []byte) error {
	var m passkeyMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &p.Credential); err != nil {
		return err
	}
	p.Label, p.AddedAt, p.Active = m.Label, m.AddedAt, m.Active
	return nil
}

// ID is the base64url credential id, which names the passkey's file.
func (p Passkey) ID() string {
	return base64.RawURLEncoding.EncodeToString(p.Credential.ID)
}

func passkeysDir(dir string) string { return filepath.Join(dir, "passkeys") }

func pendingDir(dir string) string { return filepath.Join(passkeysDir(dir), "pending") }

// ensureRegistry creates the registry (0755) and then its pending directory (0700), each owned like its
// parent.
func ensureRegistry(dir string) error {
	dirs := []struct {
		path string
		mode os.FileMode
	}{{passkeysDir(dir), 0o755}, {pendingDir(dir), 0o700}}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
		if err := os.Chmod(d.path, d.mode); err != nil {
			return err
		}
		if err := ownLikeParent(d.path); err != nil {
			return err
		}
	}
	return nil
}

// ownLikeParent gives path its directory's owner when running as root, so a file root writes in the
// signer dir stays readable and replaceable by the signer identity. Otherwise it does nothing.
func ownLikeParent(path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	st := fi.Sys().(*syscall.Stat_t)
	return os.Chown(path, int(st.Uid), int(st.Gid))
}

// writeOwned is writeMode followed by ownLikeParent.
func writeOwned(path string, data []byte, mode os.FileMode) error {
	if err := writeMode(path, data, mode); err != nil {
		return err
	}
	return ownLikeParent(path)
}

// WriteRP writes rp.json.
func WriteRP(dir string, rp RP) error {
	if err := ensureRegistry(dir); err != nil {
		return err
	}
	b, _ := json.Marshal(rp)
	return writeOwned(filepath.Join(passkeysDir(dir), "rp.json"), b, 0o644)
}

// ReadRP reads rp.json.
func ReadRP(dir string) (RP, error) {
	var rp RP
	b, err := os.ReadFile(filepath.Join(passkeysDir(dir), "rp.json"))
	if err != nil {
		return rp, err
	}
	if err := json.Unmarshal(b, &rp); err != nil {
		return rp, fmt.Errorf("rp.json: %w", err)
	}
	return rp, nil
}

// passkeyPath is the file for credential id, refusing an id that is not canonical raw base64url.
func passkeyPath(dir, id string) (string, error) {
	if _, err := base64.RawURLEncoding.Strict().DecodeString(id); err != nil || id == "" {
		return "", fmt.Errorf("invalid credential id %q", id)
	}
	return filepath.Join(passkeysDir(dir), id+".json"), nil
}

func readPasskey(path string) (Passkey, error) {
	var pk Passkey
	b, err := os.ReadFile(path)
	if err != nil {
		return pk, err
	}
	if err := json.Unmarshal(b, &pk); err != nil {
		return pk, fmt.Errorf("%s: %w", path, err)
	}
	return pk, nil
}

func writePasskey(dir string, pk Passkey) error {
	path, err := passkeyPath(dir, pk.ID())
	if err != nil {
		return err
	}
	b, _ := json.Marshal(pk)
	return writeOwned(path, b, 0o644)
}

// Passkeys lists the registry's passkeys.
func Passkeys(dir string) ([]Passkey, error) {
	paths, err := filepath.Glob(filepath.Join(passkeysDir(dir), "*.json"))
	if err != nil {
		return nil, err
	}
	var pks []Passkey
	for _, path := range paths {
		if filepath.Base(path) == "rp.json" {
			continue
		}
		pk, err := readPasskey(path)
		if err != nil {
			return nil, err
		}
		pks = append(pks, pk)
	}
	return pks, nil
}

// Activate lets passkey id ack.
func Activate(dir, id string) error {
	unlock, err := lockRegistry(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := passkeyPath(dir, id)
	if err != nil {
		return err
	}
	pk, err := readPasskey(path)
	if err != nil {
		return err
	}
	pk.Active = true
	return writePasskey(dir, pk)
}

// RemovePasskey deletes passkey id.
func RemovePasskey(dir, id string) error {
	unlock, err := lockRegistry(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path, err := passkeyPath(dir, id)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// RemoveStaleInactive deletes inactive passkeys added more than EnrollWindow before now.
func RemoveStaleInactive(dir string, now time.Time) error {
	unlock, err := lockRegistry(dir)
	if err != nil {
		return err
	}
	defer unlock()
	pks, err := Passkeys(dir)
	if err != nil {
		return err
	}
	for _, pk := range pks {
		if pk.Active || now.Sub(pk.AddedAt) <= EnrollWindow {
			continue
		}
		path, err := passkeyPath(dir, pk.ID())
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

// lockRegistry takes an exclusive flock on passkeys/.lock until unlock is called.
func lockRegistry(dir string) (unlock func(), err error) {
	if err := ensureRegistry(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(passkeysDir(dir), ".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := ownLikeParent(path); err != nil {
		f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock passkey registry: %w", err)
	}
	return func() { f.Close() }, nil
}
