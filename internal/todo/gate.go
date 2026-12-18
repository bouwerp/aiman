package todo

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	// DesignGateRef marks the design-approval gate item. Only the operator can
	// close it, and delegation is refused while it is open.
	DesignGateRef = "gate:design"
	// DesignGateText is the fixed text of the gate item.
	DesignGateText = "Design approved"
	// ReviewGateRef marks the review-approval gate item. Only the operator can
	// close it; unlike the design gate it does not block delegation.
	ReviewGateRef = "gate:review"
	// ReviewGateText is the fixed text of the review gate item.
	ReviewGateText = "Review approved"
	// ApproveGateRef marks the approval sign-off gate of a review. It is
	// serve-only: no session or route opens it through todo.gate.
	ApproveGateRef = "gate:approve"
	// ApproveGateText is the fixed text of the approval gate item.
	ApproveGateText = "Approval signed off"
	// ImageGatePrefix starts the ref of a harness image gate,
	// gate:image:<digest>. Serve opens one per session that asked for a
	// digest waiting for approval; its text names the image and is fixed per
	// item. Only the operator closes it, which approves the digest.
	ImageGatePrefix = "gate:image:"
	// RepoGatePrefix starts the ref of a repository attach gate,
	// gate:repo:<slug>. Serve opens one when a session asks to attach a
	// second repository; only the operator closes it, which attaches.
	RepoGatePrefix = "gate:repo:"
)

// gateTexts maps each gate ref to its fixed item text.
var gateTexts = map[string]string{
	DesignGateRef:  DesignGateText,
	ReviewGateRef:  ReviewGateText,
	ApproveGateRef: ApproveGateText,
}

// ServeOnlyGate reports whether ref is a gate only serve may add.
func ServeOnlyGate(ref string) bool {
	return ref == ApproveGateRef || strings.HasPrefix(ref, ImageGatePrefix) || strings.HasPrefix(ref, RepoGatePrefix)
}

// RepoGateRef is the gate ref of a repository slug, lower case.
func RepoGateRef(slug string) string { return RepoGatePrefix + strings.ToLower(slug) }

// RepoGateSlug returns the slug of a repo gate ref.
func RepoGateSlug(ref string) (string, bool) {
	s, ok := strings.CutPrefix(ref, RepoGatePrefix)
	return s, ok && s != ""
}

// RepoGateText is the fixed item text of a repo gate.
func RepoGateText(slug string) string { return "Repo approved: " + slug }

// AddRepoGate opens the repo gate for slug. An open gate is left alone; a
// dropped or done one is reopened as pending with its text reset; with none
// it inserts the open gate before the Done-when item. It reports whether the
// list changed.
func AddRepoGate(l *domain.TodoList, slug string) bool {
	ref := RepoGateRef(slug)
	for i := range l.Items {
		it := &l.Items[i]
		if it.Ref != ref {
			continue
		}
		if gateIsOpen(*it) {
			return false
		}
		it.State, it.Text = domain.TodoPending, RepoGateText(slug)
		return true
	}
	return insertGate(l, ref, RepoGateText(slug))
}

// ClosedRepoGates returns the slugs whose repo gate was open in prev and is
// done in next.
func ClosedRepoGates(prev, next domain.TodoList) []string {
	return repoGatesBecoming(prev, next, domain.TodoDone)
}

// DroppedRepoGates returns the slugs whose repo gate was open in prev and is
// dropped in next.
func DroppedRepoGates(prev, next domain.TodoList) []string {
	return repoGatesBecoming(prev, next, domain.TodoDropped)
}

func repoGatesBecoming(prev, next domain.TodoList, state domain.TodoState) []string {
	var out []string
	for _, was := range prev.Items {
		slug, ok := RepoGateSlug(was.Ref)
		if !ok || !gateIsOpen(was) {
			continue
		}
		i := slices.IndexFunc(next.Items, func(it domain.TodoItem) bool { return it.ID == was.ID })
		if i >= 0 && next.Items[i].State == state && next.Items[i].Ref == was.Ref {
			out = append(out, slug)
		}
	}
	return out
}

// ImageGateRef is the gate ref of an image digest.
func ImageGateRef(digest string) string { return ImageGatePrefix + digest }

// ImageGateDigest returns the digest of an image gate ref.
func ImageGateDigest(ref string) (string, bool) {
	d, ok := strings.CutPrefix(ref, ImageGatePrefix)
	return d, ok && d != ""
}

// isGateRef reports whether ref names a gate: a fixed one or an image gate.
func isGateRef(ref string) bool {
	if _, ok := gateTexts[ref]; ok {
		return true
	}
	if _, ok := ImageGateDigest(ref); ok {
		return true
	}
	_, ok := RepoGateSlug(ref)
	return ok
}

// AddImageGate inserts the open image gate for digest with text before the
// Done-when item, or at the end. It reports whether it added one; a list that
// already holds the gate, open or not, gets none.
func AddImageGate(l *domain.TodoList, digest, text string) bool {
	return insertGate(l, ImageGateRef(digest), text)
}

// ClosedImageGates returns the digests whose image gate was open in prev and
// is done in next.
func ClosedImageGates(prev, next domain.TodoList) []string {
	var out []string
	for _, was := range prev.Items {
		d, ok := ImageGateDigest(was.Ref)
		if !ok || !gateIsOpen(was) {
			continue
		}
		i := slices.IndexFunc(next.Items, func(it domain.TodoItem) bool { return it.ID == was.ID })
		if i >= 0 && next.Items[i].State == domain.TodoDone && next.Items[i].Ref == was.Ref {
			out = append(out, d)
		}
	}
	return out
}

// ErrGateLocked wraps a change that would let a session close, drop, remove or
// edit an open gate, or change or remove a dropped one. It wraps ErrInvalid.
var ErrGateLocked = fmt.Errorf("%w: only the operator can change this gate", ErrInvalid)

// GateText returns the fixed item text of the gate for ref and whether ref
// names a gate.
func GateText(ref string) (string, bool) {
	text, ok := gateTexts[ref]
	return text, ok
}

// AddGate inserts the open gate item for ref before the Done-when item, or at
// the end when there is none. It reports whether it added one; an unknown ref
// or a list that already holds the gate adds nothing.
func AddGate(l *domain.TodoList, ref string) bool {
	text, ok := gateTexts[ref]
	if !ok {
		return false
	}
	return insertGate(l, ref, text)
}

func insertGate(l *domain.TodoList, ref, text string) bool {
	for _, it := range l.Items {
		if it.Ref == ref {
			return false
		}
	}
	gate := domain.TodoItem{Text: text, State: domain.TodoPending, Ref: ref}
	at := slices.IndexFunc(l.Items, func(it domain.TodoItem) bool { return it.Ref == DoneRef })
	if at < 0 {
		at = len(l.Items)
	}
	l.Items = slices.Insert(l.Items, at, gate)
	return true
}

func gateIsOpen(it domain.TodoItem) bool {
	return isGateRef(it.Ref) && (it.State == domain.TodoPending || it.State == domain.TodoActive)
}

// GateOpen reports whether the list holds the gate for ref, still pending or active.
func GateOpen(l domain.TodoList, ref string) bool {
	return slices.ContainsFunc(l.Items, func(it domain.TodoItem) bool { return it.Ref == ref && gateIsOpen(it) })
}

// GuardGate returns an error wrapping ErrGateLocked when prev holds an open
// gate that next drops, closes, or renames, or a dropped gate that next changes
// in any way or removes. A drop is the operator's decision, so a session cannot
// undo it. Moving the item is allowed.
func GuardGate(prev, next domain.TodoList) error {
	for _, was := range prev.Items {
		dropped := isGateRef(was.Ref) && was.State == domain.TodoDropped
		if !gateIsOpen(was) && !dropped {
			continue
		}
		i := slices.IndexFunc(next.Items, func(it domain.TodoItem) bool { return it.ID == was.ID })
		if i < 0 {
			return fmt.Errorf("%w: item %s was removed", ErrGateLocked, was.ID)
		}
		now := next.Items[i]
		stateKept := gateIsOpen(now)
		if dropped {
			stateKept = now.State == domain.TodoDropped
		}
		if !stateKept || now.Text != was.Text || now.Ref != was.Ref {
			return fmt.Errorf("%w: item %s was changed", ErrGateLocked, was.ID)
		}
	}
	return nil
}

// ClampGate restores an open gate's State, Text and Ref from prev after a merge
// that may have ticked, dropped or renamed it, and keeps everything else in
// next. It returns ErrGateLocked only when the gate item is gone.
func ClampGate(prev domain.TodoList, next *domain.TodoList) error {
	for _, was := range prev.Items {
		if !gateIsOpen(was) {
			continue
		}
		i := slices.IndexFunc(next.Items, func(it domain.TodoItem) bool { return it.ID == was.ID })
		if i < 0 {
			return fmt.Errorf("%w: item %s was removed", ErrGateLocked, was.ID)
		}
		next.Items[i].State, next.Items[i].Text, next.Items[i].Ref = was.State, was.Text, was.Ref
	}
	return nil
}
