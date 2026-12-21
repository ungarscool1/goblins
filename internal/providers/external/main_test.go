package external_test

import (
	"os"
	"path/filepath"
	"testing"
)

// The test binary is also the misbehaving provider the tests run: see misbehave.
func TestMain(m *testing.M) {
	if mode := os.Getenv("GOBLINS_TEST_PROVIDER"); mode != "" {
		misbehave(mode)
		return
	}
	code := m.Run()
	if bin, err := exampleOnce(); err == nil {
		_ = os.RemoveAll(filepath.Dir(bin))
	}
	os.Exit(code)
}
