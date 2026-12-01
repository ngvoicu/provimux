package savings

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

// designDir is the design this package is built from; its examples are the tests' expected values.
var designDir = filepath.Join("..", "..", "..", ".github", "provimux", "design", "savings")

func readDesign(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(designDir, name))
	if err != nil {
		t.Fatalf("read design file: %v", err)
	}
	return data
}

func fptr(v float64) *float64 { return &v }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
