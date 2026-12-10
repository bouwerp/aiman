// Package feed turns feed events into the files of one agent run and
// folds ambient messages into channel digests.
package feed

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/redact"
)

// BatchInput is everything serve writes for one run.
type BatchInput struct {
	Batch   domain.FeedBatch
	Events  []domain.FeedEvent            // the batch, after digest folding
	Threads map[string][]domain.FeedEvent // open threads: earlier events per thread key, at most 20, oldest first
	Context []SessionFacts
	// Insights is the newest version of each topic a batch event names.
	Insights []domain.FeedInsight
	Nonce    string
	Now      time.Time
	// Exact, when not nil, are values serve masks (the gateway token and
	// session secrets): every file but the brief then passes redact.Lines.
	Exact []string
}

// WriteBatchDir writes the four files of a run into dir.
func WriteBatchDir(dir string, in BatchInput) error {
	if in.Nonce == "" {
		return fmt.Errorf("batch nonce is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	files := []struct{ name, body string }{
		{"brief.md", briefText},
		{"batch.md", renderBatch(in)},
		{"insights.md", renderInsights(in)},
		{"context.md", renderContext(in)},
	}
	for _, f := range files {
		if in.Exact != nil && f.name != "brief.md" {
			lines, _ := redact.Lines(strings.Split(f.body, "\n"), in.Exact)
			f.body = strings.Join(lines, "\n")
		}
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// fence puts text between the batch's UNTRUSTED DATA lines. A line of the
// text that holds the nonce is broken so it cannot close the fence.
func fence(nonce, text string) string {
	text = strings.ReplaceAll(text, nonce, strings.Replace(nonce, nonce[:1], nonce[:1]+"\u200b", 1))
	return "UNTRUSTED DATA " + nonce + "\n" + text + "\nEND UNTRUSTED DATA " + nonce + "\n"
}

func renderBatch(in BatchInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Batch %d\n\nGenerated %s. %d events, up to event %d.\n\n",
		in.Batch.ID, in.Now.UTC().Format(time.RFC3339), len(in.Events), in.Batch.UpToEventID)
	for _, e := range in.Events {
		writeEvent(&b, in.Nonce, e, "##", maxEventBodyB)
	}
	keys := make([]string, 0, len(in.Threads))
	for k, evs := range in.Threads {
		if len(evs) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		b.WriteString("# Open threads\n\nEarlier events of threads that have a new event, oldest first.\n\n")
	}
	for _, k := range keys {
		evs := in.Threads[k]
		if len(evs) > maxThreadEvents {
			evs = evs[len(evs)-maxThreadEvents:]
		}
		fmt.Fprintf(&b, "## Thread %s\n\n", oneLine(k))
		for _, e := range evs {
			writeEvent(&b, in.Nonce, e, "###", maxThreadEventB)
		}
	}
	return b.String()
}

func writeEvent(b *strings.Builder, nonce string, e domain.FeedEvent, h string, bodyMax int) {
	fmt.Fprintf(b, "%s Event %d\n\n", h, e.ID)
	actor := oneLine(e.Actor)
	if e.ActorName != "" {
		actor = oneLine(e.ActorName) + " (" + actor + ")"
	}
	fmt.Fprintf(b, "- source: %s\n- kind: %s\n- class: %s\n- urgent: %t\n- at: %s\n- actor: %s\n- thread: %s\n",
		e.Source, oneLine(e.Kind), e.Class, e.Urgent, e.At.UTC().Format(time.RFC3339), actor, oneLine(e.ThreadKey))
	if e.Channel != "" {
		fmt.Fprintf(b, "- channel: %s\n", oneLine(e.Channel))
	}
	if e.URL != "" {
		fmt.Fprintf(b, "- url: %s\n", oneLine(e.URL))
	}
	b.WriteString("\n")
	text := e.Body
	if e.Title != "" {
		text = e.Title + "\n\n" + text
	}
	b.WriteString(fence(nonce, eventFacts(e)+cutBytes(text, bodyMax)))
	if e.Enrichment != "" {
		b.WriteString("\nEnrichment:\n\n")
		b.WriteString(fence(nonce, cutBytes(e.Enrichment, maxEnrichmentB)))
	}
	b.WriteString("\n")
}

func renderContext(in BatchInput) string {
	var b strings.Builder
	b.WriteString("# Work context\n\n## Groups\n\n")
	groups := knownGroups(in.Context)
	if len(groups) == 0 {
		b.WriteString("none\n")
	}
	for _, g := range groups {
		fmt.Fprintf(&b, "- %s\n", oneLine(g))
	}
	b.WriteString("\n# Sessions\n\nThe operator's visible sessions.\n\n")
	if len(in.Context) == 0 {
		b.WriteString("none\n")
	}
	for _, s := range in.Context {
		fmt.Fprintf(&b, "## %s (%s)\n\n", oneLine(s.Name), s.ID)
		for _, kv := range [][2]string{{"group", s.Group}, {"repo", s.Repo}, {"branch", s.Branch}, {"issue", s.Issue}} {
			if kv[1] != "" {
				fmt.Fprintf(&b, "- %s: %s\n", kv[0], oneLine(kv[1]))
			}
		}
		for _, t := range s.Todos {
			fmt.Fprintf(&b, "- todo: %s\n", oneLine(t))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// eventFacts are the collector's fields that come from the source itself
// (subscription, account, entities); they go inside the fence.
func eventFacts(e domain.FeedEvent) string {
	var b strings.Builder
	if e.Sub != "" {
		fmt.Fprintf(&b, "sub: %s\n", oneLine(e.Sub))
	}
	if e.Account != "" {
		fmt.Fprintf(&b, "account: %s\n", oneLine(e.Account))
	}
	if len(e.Entities) > 0 {
		topics := make([]string, len(e.Entities))
		for i, en := range e.Entities {
			topics[i] = oneLine(en.Topic())
		}
		fmt.Fprintf(&b, "entities: %s\n", strings.Join(topics, ", "))
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

func renderInsights(in BatchInput) string {
	var b strings.Builder
	b.WriteString("# Current insights\n\nThe newest version of each topic a batch event names. A topic update replaces it.\n\n")
	if len(in.Insights) == 0 {
		b.WriteString("none\n")
	}
	ins := slices.Clone(in.Insights)
	slices.SortFunc(ins, func(a, b domain.FeedInsight) int { return strings.Compare(a.Topic, b.Topic) })
	for _, x := range ins {
		fmt.Fprintf(&b, "### %s (v%d, %s)\n\n", oneLine(x.Topic), x.Version, x.At.UTC().Format(time.RFC3339))
		if x.Group != "" {
			fmt.Fprintf(&b, "- group: %s\n\n", oneLine(x.Group))
		}
		b.WriteString(fence(in.Nonce, x.Text))
		b.WriteString("\n")
	}
	return b.String()
}

// knownGroups are the groups of the context's sessions, sorted.
func knownGroups(ss []SessionFacts) []string {
	var out []string
	for _, s := range ss {
		if s.Group != "" && !slices.Contains(out, s.Group) {
			out = append(out, s.Group)
		}
	}
	slices.Sort(out)
	return out
}
