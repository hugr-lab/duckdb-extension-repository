package credential_test

import (
	"os"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// TestMain drops the databases the store suite made for this package's run (storetest.Cleanup).
func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}
