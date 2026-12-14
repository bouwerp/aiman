package gateway

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/bouwerp/aiman/internal/server"
)

// deviceSourced are the context methods whose notes record the phone as their
// source. Serve honours source device only from an operator call, which every
// gateway call is.
var deviceSourced = map[string]bool{"context.put": true, "context.vote": true}

// deviceContextParams sets "source": "device" in the params of context.put and
// context.vote, overriding any source the device sent. Other methods' params
// come back unchanged.
func deviceContextParams(method string, params json.RawMessage) (json.RawMessage, error) {
	if !deviceSourced[method] {
		return params, nil
	}
	if len(params) == 0 {
		return json.RawMessage(`{"source":"device"}`), nil
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(params, &p); err != nil || p == nil {
		return nil, errors.New(method + " params must be a JSON object")
	}
	p["source"] = json.RawMessage(`"device"`)
	return json.Marshal(p)
}

// contextPutScope holds the context.put params that make a note the host's.
type contextPutScope struct {
	NS   string `json:"ns"`
	Host bool   `json:"host"`
}

// admitContextPut refuses a host note from a device without allow_destructive:
// a host note reaches every session on the host, not one repository's.
func admitContextPut(w http.ResponseWriter, body rpcBody) bool {
	if body.Method != "context.put" {
		return true
	}
	var p contextPutScope
	if len(body.Params) > 0 {
		if err := json.Unmarshal(body.Params, &p); err != nil {
			writeJSONError(w, http.StatusBadRequest, body.ID, server.CodeInvalidParams, err.Error())
			return false
		}
	}
	if p.NS != "host" && !p.Host {
		return true
	}
	writeJSONError(w, http.StatusForbidden, body.ID, "forbidden", "a host note needs allow_destructive", needsDestructiveData(body.Method))
	return false
}
