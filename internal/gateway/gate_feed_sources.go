package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
)

// feedPauseKeys are the only params a device without allow_destructive may
// send to feed.source_set: pausing or resuming a subscription.
var feedPauseKeys = map[string]bool{"id": true, "paused_until": true}

// deviceFeedSourceSetOK reports whether a device without allow_destructive
// may send these params. Serve decodes params without regard to case, so the
// keys are compared in lower case; params it cannot read are refused.
func deviceFeedSourceSetOK(params json.RawMessage) bool {
	var keys map[string]json.RawMessage
	if len(params) == 0 {
		return true
	}
	if json.Unmarshal(params, &keys) != nil {
		return false
	}
	for k := range keys {
		if !feedPauseKeys[strings.ToLower(k)] {
			return false
		}
	}
	return true
}

// admitFeedSourceSet refuses a feed.source_set that changes more than
// paused_until from a device without allow_destructive.
func admitFeedSourceSet(w http.ResponseWriter, body rpcBody) bool {
	if body.Method != "feed.source_set" || deviceFeedSourceSetOK(body.Params) {
		return true
	}
	writeJSONError(w, http.StatusForbidden, body.ID, "forbidden",
		"feed.source_set beyond paused_until needs allow_destructive", needsDestructiveData(body.Method))
	return false
}
