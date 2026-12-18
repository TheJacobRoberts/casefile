package idempotency_test

import (
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// TestMain terminates the package's shared test containers when its tests end.
func TestMain(m *testing.M) { testsupport.Main(m) }
