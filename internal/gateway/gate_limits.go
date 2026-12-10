package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/bouwerp/aiman/internal/server"
)

// limitsParams holds the session.limits params that make the call a write.
type limitsParams struct {
	MemoryHigh string `json:"memory_high"`
	MemoryMax  string `json:"memory_max"`
	Clear      bool   `json:"clear"`
	Force      bool   `json:"force"`
}

// admitSessionLimits lets a device without allow_destructive read a session's
// limits only: a size, clear or force changes a running scope, and is decided
// on the params before serve is called.
func admitSessionLimits(w http.ResponseWriter, body rpcBody) bool {
	if body.Method != "session.limits" {
		return true
	}
	var p limitsParams
	if len(body.Params) > 0 {
		if err := json.Unmarshal(body.Params, &p); err != nil {
			writeJSONError(w, http.StatusBadRequest, body.ID, server.CodeInvalidParams, err.Error())
			return false
		}
	}
	if strings.TrimSpace(p.MemoryHigh) == "" && strings.TrimSpace(p.MemoryMax) == "" && !p.Clear && !p.Force {
		return true
	}
	writeJSONError(w, http.StatusForbidden, body.ID, "forbidden", "changing a session's limits needs allow_destructive", needsDestructiveData(body.Method))
	return false
}
