package selfupdate

// Acceptance tests for the shared-memory design (piece M1). Do not edit.

import (
	"testing"

	"github.com/bouwerp/aiman/internal/infra/remotesvc"
)

func TestMemoryRestartOperation(t *testing.T) {
	if OpRestartMemory != "restart-memory" || !IsOperation(OpRestartMemory) {
		t.Fatalf("restart-memory is not an operation (%q)", OpRestartMemory)
	}
	if RestartOperation(remotesvc.KindMemory) != OpRestartMemory {
		t.Errorf("RestartOperation(memory) = %q", RestartOperation(remotesvc.KindMemory))
	}
	if k, ok := OperationKind(OpRestartMemory); !ok || k != remotesvc.KindMemory {
		t.Errorf("OperationKind = %q %v", k, ok)
	}
}
