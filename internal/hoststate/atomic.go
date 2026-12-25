package hoststate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/desklet-io/desklet/internal/atomicfile"
)

func WriteFile(path string, data []byte) error {
	return atomicfile.Write(path, data)
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	return atomicfile.Write(path, data)
}

func readJSON(path string, v any) error {
	data, err := atomicfile.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}
