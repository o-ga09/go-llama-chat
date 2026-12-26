package chat_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func replaceJSON(t *testing.T, data []byte, changes map[string]any) []byte {
	t.Helper()
	var v map[string]any
	assert.NoError(t, json.Unmarshal(data, &v))
	maps.Copy(v, changes)
	out, err := json.Marshal(v)
	assert.NoError(t, err)
	return out
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	target := filepath.Join(dir, name)
	assert.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
	assert.NoError(t, os.WriteFile(target, []byte(content), 0o600))
}
