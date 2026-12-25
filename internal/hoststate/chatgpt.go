package hoststate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/desklet-io/desklet/internal/atomicfile"
)

type ChatGPTTokens struct {
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id"`
}

func (d *Dir) LoadChatGPT(runtime string) (ChatGPTTokens, bool, error) {
	path, err := d.idPath(runtime, "runtimes", runtime, "auth.json")
	if err != nil {
		return ChatGPTTokens{}, false, err
	}

	var file struct {
		Tokens *ChatGPTTokens `json:"tokens"`
	}
	if err := readJSON(path, &file); err != nil {
		return ChatGPTTokens{}, false, err
	}
	if file.Tokens == nil {
		return ChatGPTTokens{}, false, nil
	}

	t := *file.Tokens
	return t, t.IDToken != "" && t.AccessToken != "" && t.RefreshToken != "" && t.AccountID != "", nil
}

func (d *Dir) SaveChatGPT(runtime string, t ChatGPTTokens, now time.Time) error {
	path, err := d.idPath(runtime, "runtimes", runtime, "auth.json")
	if err != nil {
		return err
	}

	data, err := atomicfile.Read(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	tokens := map[string]json.RawMessage{}
	if raw, ok := file["tokens"]; ok {
		if err := json.Unmarshal(raw, &tokens); err != nil {
			return fmt.Errorf("decode %s: %w", path, err)
		}
	}

	for name, value := range map[string]string{"id_token": t.IDToken, "access_token": t.AccessToken,
		"refresh_token": t.RefreshToken, "account_id": t.AccountID} {
		tokens[name] = mustRaw(value)
	}
	file["tokens"] = mustRaw(tokens)
	file["last_refresh"] = mustRaw(now.UTC().Format(time.RFC3339Nano))
	return writeJSON(path, file)
}

func (d *Dir) MarkChatGPTRefused(runtime, refreshToken string) error {
	path, err := d.idPath(runtime, "runtimes", runtime, "desklet-auth.refused")
	if err != nil {
		return err
	}
	return WriteFile(path, []byte(fingerprint(refreshToken)))
}

func (d *Dir) ChatGPTRefused(runtime, refreshToken string) (bool, error) {
	path, err := d.idPath(runtime, "runtimes", runtime, "desklet-auth.refused")
	if err != nil {
		return false, err
	}

	data, err := atomicfile.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return string(data) == fingerprint(refreshToken), nil
}

func fingerprint(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Codex's own auth.lock is not shared: Codex may wait on it during its login, which runs under this lock
func (d *Dir) LockChatGPT(ctx context.Context, runtime string) (unlock func(), err error) {
	fl, err := d.chatGPTLock(runtime)
	if err != nil {
		return nil, err
	}

	if _, err := fl.TryLockContext(ctx, lockInterval); err != nil {
		return nil, fmt.Errorf("lock the sign-in: %w", err)
	}
	return func() { _ = fl.Unlock() }, nil
}

func (d *Dir) TryLockChatGPT(runtime string) (unlock func(), ok bool, err error) {
	fl, err := d.chatGPTLock(runtime)
	if err != nil {
		return nil, false, err
	}

	ok, err = fl.TryLock()
	if err != nil {
		return nil, false, fmt.Errorf("lock the sign-in: %w", err)
	}
	if !ok {
		return nil, false, nil
	}
	return func() { _ = fl.Unlock() }, true, nil
}

func (d *Dir) chatGPTLock(runtime string) (*flock.Flock, error) {
	path, err := d.idPath(runtime, "runtimes", runtime, "desklet-auth.lock")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create the runtime folder: %w", err)
	}
	return flock.New(path), nil
}

func mustRaw(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
