package aliases

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

func TestAliases(t *testing.T) {
	if Canonical(pkgtype.DuckDBExtension, "postgres") != "postgres_scanner" || Canonical(pkgtype.DuckDBExtension, "s3") != "httpfs" || Canonical(pkgtype.DuckDBExtension, "httpfs") != "" {
		t.Fatal("aliases")
	}
	if Canonical("other_type", "postgres") != "" {
		t.Fatal("an alias for a package of another type")
	}
}
