package memory

import (
	"fmt"
	"strings"
)

// HostBank holds cross-repo conventions, operator preferences and tooling
// facts. Every session reads it; only the operator writes it.
const HostBank = "host"

// Mission is every bank's retain and reflect mission.
const Mission = "Keep decisions and their reasons, pitfalls and how they were fixed, repository conventions, commands that work, and operator preferences. Drop chatter, transient status, file listings and anything that looks like a secret."

const repoBankPrefix = "repo:"

// overviewQuery is the source query of a repo bank's overview page.
const overviewQuery = "What does this repository do, how is it built and tested, and which conventions and pitfalls should a new contributor know?"

// RepoBank is the bank id of a repository slug: repo:<owner>__<name>, lower
// case. A Hindsight bank id may not hold '/', and a GitHub owner has no '_',
// so the first "__" splits it back.
func RepoBank(slug string) (string, error) {
	owner, name, ok := strings.Cut(slug, "/")
	if !ok || !slugPart(owner) || !slugPart(name) || strings.Contains(owner, "__") {
		return "", fmt.Errorf("%w: repository %q is not owner/name", ErrInvalid, slug)
	}
	return repoBankPrefix + strings.ToLower(owner) + "__" + strings.ToLower(name), nil
}

// RepoOfBank is the lower-case owner/name of a repo bank id.
func RepoOfBank(bank string) (string, bool) {
	rest, ok := strings.CutPrefix(bank, repoBankPrefix)
	if !ok {
		return "", false
	}
	owner, name, ok := strings.Cut(rest, "__")
	if !ok || !slugPart(owner) || !slugPart(name) {
		return "", false
	}
	return owner + "/" + name, true
}

// validBank reports whether bank is host or a well-formed repo bank.
func validBank(bank string) bool {
	if bank == HostBank {
		return true
	}
	_, ok := RepoOfBank(bank)
	return ok
}

func slugPart(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}
