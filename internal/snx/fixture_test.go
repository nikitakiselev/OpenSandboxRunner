package snx

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testFixture struct {
	db  *Store
	now time.Time
}

func fixture(t *testing.T) *testFixture {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "snx.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	f := &testFixture{db: db, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)}
	db.now = func() time.Time { return f.now }
	return f
}
