package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"snx/internal/snx"
)

func TestBind(t *testing.T) {
	const example = "../../deploy/snx.json"
	c, err := snx.LoadConfig(example)
	require.NoError(t, err)
	require.Equal(t, "192.168.88.68:8080", c.Listen)
	data, err := os.ReadFile(example)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(path, bytes.ReplaceAll(data, []byte("192.168.88.68"), []byte("0.0.0.0")), 0600))
	_, err = snx.LoadConfig(path)
	require.Error(t, err)
}
