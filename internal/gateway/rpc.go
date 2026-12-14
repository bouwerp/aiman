package gateway

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/bouwerp/aiman/internal/server"
)

type rpcBody struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	ID     string          `json:"id"`
}

func (s *Server) rpc(w http.ResponseWriter, r *http.Request) {
	var body rpcBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if body.Method == "" {
		http.Error(w, "missing method", http.StatusBadRequest)
		return
	}
	if !s.admitDevice(w, r, body) {
		return
	}
	if body.Method == "pty.attach" || body.Method == "session.events" {
		http.Error(w, body.Method+" is a websocket method", http.StatusBadRequest)
		return
	}
	if body.Method == "push.register" || body.Method == "push.unregister" {
		s.handlePushRPC(w, body)
		return
	}
	if body.Method == "gateway.restart_serve" {
		s.handleRestartServe(w, body)
		return
	}
	params := body.Params
	if !principalFrom(r.Context()).host {
		var err error
		if params, err = deviceContextParams(body.Method, params); err != nil {
			writeJSONError(w, http.StatusBadRequest, body.ID, server.CodeInvalidParams, err.Error())
			return
		}
	}
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	resp, err := serveClient(s.Socket).CallRaw(body.Method, params)
	writeSocketResponse(w, resp, err)
}

// admitDevice applies a device token's limits and answers the request when they
// refuse it. The host token is not limited.
func (s *Server) admitDevice(w http.ResponseWriter, r *http.Request, body rpcBody) bool {
	p := principalFrom(r.Context())
	if p.host {
		return true
	}
	if !deviceMayCall(body.Method, p.device.AllowDestructive) {
		msg := "method " + body.Method + " is not allowed for device tokens"
		if deviceDestructive[body.Method] {
			writeJSONError(w, http.StatusForbidden, body.ID, "forbidden", msg, needsDestructiveData(body.Method))
		} else {
			writeJSONError(w, http.StatusForbidden, body.ID, "forbidden", msg)
		}
		return false
	}
	if !admitLocalModels(w, body) {
		return false
	}
	if p.device.AllowDestructive {
		return true
	}
	if !admitContextPut(w, body) {
		return false
	}
	if !admitSessionLimits(w, body) {
		return false
	}
	if !admitFeedSourceSet(w, body) {
		return false
	}
	if !gateCheckedMethod(body.Method) {
		return true
	}
	return s.admitTodoEdit(w, body)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	params := json.RawMessage("{}")
	if g := r.URL.Query().Get("group"); g != "" {
		b, err := json.Marshal(map[string]string{"group": g})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		params = b
	}
	resp, err := serveClient(s.Socket).CallRaw("session.list", params)
	writeSocketResponse(w, resp, err)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	params, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp, err := serveClient(s.Socket).CallRaw("session.get", params)
	writeSocketResponse(w, resp, err)
}
