package signer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/tunedev/vouch/internal/core/review"
	"github.com/tunedev/vouch/internal/run"
)

// SignStatement validates the statement read from in, signs it with dir's key, and writes it and its
// signature to dir/acks, removing any passkey record of an earlier ack of the review. It returns the
// armored signature.
func SignStatement(ctx context.Context, dir string, in io.Reader, timeout time.Duration) ([]byte, error) {
	var st review.AckStatement
	dec := json.NewDecoder(io.LimitReader(in, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return nil, fmt.Errorf("statement: %w", err)
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	if err := os.Remove(passkeyRecordPath(dir, st.ReviewID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	body, _ := json.Marshal(st)
	return signAndWrite(ctx, dir, body, st, timeout)
}

// signAndWrite writes body, the encoded st, to dir/acks/<review id>.json and signs it with dir's key. It
// returns the armored signature.
func signAndWrite(ctx context.Context, dir string, body []byte, st review.AckStatement, timeout time.Duration) ([]byte, error) {
	base := filepath.Join(dir, "acks", st.ReviewID)
	if err := os.Remove(base + ".json.sig"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.WriteFile(base+".json", body, 0o644); err != nil {
		return nil, err
	}
	if err := os.Chmod(base+".json", 0o644); err != nil {
		return nil, err
	}
	if _, err := run.Cmd(ctx, timeout, "", nil, "ssh-keygen", "-q", "-Y", "sign", "-f", filepath.Join(dir, "signing_key"),
		"-n", Namespace, base+".json"); err != nil {
		os.Remove(base + ".json")
		return nil, err
	}
	if err := os.Chmod(base+".json.sig", 0o644); err != nil {
		return nil, err
	}
	return os.ReadFile(base + ".json.sig")
}
