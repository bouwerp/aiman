package localmodels

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
)

func (r *Reconciler) stateLocked() State {
	out := State{Rev: r.file.Rev, Endpoints: make([]EndpointState, 0, len(r.file.Endpoints))}
	for _, e := range r.file.Endpoints {
		out.Endpoints = append(out.Endpoints, EndpointState{
			HostEndpoint: e,
			Provider:     "aiman-" + e.ID,
			Applied:      r.applied[e.ID],
		})
	}
	return out
}

func (r *Reconciler) commitLocked() error {
	r.file.Rev++
	r.dirtyApp = true
	return config.SaveHostLocalModels(r.home, r.file)
}

func (r *Reconciler) applyLocked(ctx context.Context) {
	var blocks []config.LocalModel
	var enabledIDs []string
	for _, e := range r.file.Endpoints {
		if !e.Enabled {
			continue
		}
		blocks = append(blocks, e.LocalModel())
		enabledIDs = append(enabledIDs, e.ID)
	}
	res, err := r.applyFn(ctx, blocks)
	r.last, r.lastOK = res, true
	r.dirtyApp = false
	at := time.Now()
	if err != nil {
		msg := err.Error()
		for _, id := range enabledIDs {
			r.applied[id] = Applied{OK: false, Error: msg, At: at, Conflicts: res.Conflicts}
		}
		r.dirtyApp = true
		return
	}
	for _, id := range enabledIDs {
		r.applied[id] = Applied{OK: true, At: at, Conflicts: res.Conflicts}
	}
}

func (r *Reconciler) indexLocked(id string) int {
	for i, e := range r.file.Endpoints {
		if e.ID == id {
			return i
		}
	}
	return -1
}

func (r *Reconciler) idByURLLocked(canon string) string {
	for _, e := range r.file.Endpoints {
		if e.BaseURL == canon {
			return e.ID
		}
	}
	return ""
}

func (r *Reconciler) allocIDLocked(base string) string {
	base = sanitizeID(base)
	if base == "" {
		base = "endpoint"
	}
	if r.indexLocked(base) < 0 {
		return base
	}
	for n := 2; ; n++ {
		id := fmt.Sprintf("%s-%d", base, n)
		if len(id) > 31 {
			id = id[:31]
		}
		if r.indexLocked(id) < 0 {
			return id
		}
	}
}

func (r *Reconciler) markUnreachableLocked(base string) bool {
	changed := false
	for i := range r.file.Endpoints {
		e := &r.file.Endpoints[i]
		if e.BaseURL != base {
			continue
		}
		if e.Reachable {
			e.Reachable = false
			changed = true
		}
	}
	return changed
}

// mergeProbeLocked updates or adds an endpoint for a successful probe.
// isNew is true when a candidate was created.
func (r *Reconciler) mergeProbeLocked(base, kind string, models []config.LocalModelEntry) (config.HostEndpoint, bool, bool) {
	if containsURL(r.file.Suppressed, base) {
		return config.HostEndpoint{}, false, false
	}
	for i := range r.file.Endpoints {
		e := &r.file.Endpoints[i]
		if e.BaseURL != base {
			continue
		}
		changed := false
		if !e.Reachable {
			e.Reachable = true
			changed = true
		}
		if kind != "" && e.Kind != kind {
			e.Kind = kind
			changed = true
		}
		if len(models) > 0 && !sameEntries(e.Observed, models) {
			e.Observed = append([]config.LocalModelEntry(nil), models...)
			changed = true
		}
		return *e, false, changed
	}
	idBase := kind
	if idBase == "" {
		idBase = "endpoint"
	}
	e := config.HostEndpoint{
		ID:        r.allocIDLocked(idBase),
		Name:      idBase,
		BaseURL:   base,
		Kind:      kind,
		Source:    "detected",
		Enabled:   false,
		Lean:      true,
		Observed:  append([]config.LocalModelEntry(nil), models...),
		Reachable: true,
	}
	r.file.Endpoints = append(r.file.Endpoints, e)
	return e, true, true
}

func sameEntries(a, b []config.LocalModelEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func endpointOf(st State, id string) EndpointState {
	for _, e := range st.Endpoints {
		if e.ID == id {
			return e
		}
	}
	return EndpointState{}
}

func containsURL(list []string, u string) bool {
	for _, s := range list {
		if s == u {
			return true
		}
	}
	return false
}

func appendUnique(list []string, u string) []string {
	if containsURL(list, u) {
		return list
	}
	return append(list, u)
}

func removeURL(list []string, u string) []string {
	out := list[:0:0]
	for _, s := range list {
		if s != u {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func loopbackURL(canon string) bool {
	u, err := url.Parse(canon)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func idFromURL(canon string) string {
	u, err := url.Parse(canon)
	if err != nil {
		return "endpoint"
	}
	return sanitizeID(u.Hostname())
}

func sanitizeID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.' || r == '_' || r == ':' || r == ' ':
			if b.Len() > 0 {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	if out == "" {
		return ""
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "e-" + out
	}
	if len(out) > 31 {
		out = out[:31]
	}
	return strings.Trim(out, "-")
}

func (r *Reconciler) emit(st State, found []config.HostEndpoint) {
	for _, e := range found {
		if r.onFound != nil {
			r.onFound(e)
		}
	}
	if r.onChange != nil {
		r.onChange(st)
	}
}
