package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
)

// deviceLocalModelsParamsOK reports whether a device may send these params.
// key_ref names a host secret file or variable, so a device never sets it: it
// is false for local_models.add or local_models.set carrying a key_ref key,
// whatever its value.
func deviceLocalModelsParamsOK(method string, params json.RawMessage) bool {
	if method != "local_models.add" && method != "local_models.set" {
		return true
	}
	var keys map[string]json.RawMessage
	if len(params) == 0 || json.Unmarshal(params, &keys) != nil {
		return true // serve rejects params it cannot decode
	}
	for k := range keys {
		if strings.EqualFold(k, "key_ref") {
			return false
		}
	}
	return true
}

// admitLocalModels refuses a device's key_ref, with or without
// allow_destructive.
func admitLocalModels(w http.ResponseWriter, body rpcBody) bool {
	if deviceLocalModelsParamsOK(body.Method, body.Params) {
		return true
	}
	writeJSONError(w, http.StatusForbidden, body.ID, "forbidden", "key_ref is host-only",
		map[string]string{"reason": "key_ref is host-only"})
	return false
}
