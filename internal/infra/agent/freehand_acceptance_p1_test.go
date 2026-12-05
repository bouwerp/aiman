// Acceptance tests for the FreeHand design (piece P1). Do not edit.

package agent

import (
	"reflect"
	"testing"
)

func TestFreehandFindKnown(t *testing.T) {
	for _, in := range []string{"freehand", "FreeHand"} {
		a, ok := FindKnown(in)
		if !ok {
			t.Fatalf("FindKnown(%q) not found", in)
		}
		if a.Name != "FreeHand" || a.Command != "freehand" {
			t.Errorf("FindKnown(%q) = %q/%q, want FreeHand/freehand", in, a.Name, a.Command)
		}
	}
}

func TestFreehandScanFinds(t *testing.T) {
	got := scanNames(t, &versionExecutor{has: map[string]bool{"freehand": true}})
	if got["FreeHand"] != "freehand" {
		t.Fatalf("FreeHand not scanned: %v", got)
	}
}

func TestFreehandLaunchCatalog(t *testing.T) {
	c := LaunchCatalogFor("freehand")
	if len(c.Models) == 0 || c.Models[0] != "claude-opus-5-5" {
		t.Fatalf("default (first) model = %v, want claude-opus-5-5 first", c.Models)
	}
	for _, m := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5-2"} {
		found := false
		for _, have := range c.Models {
			if have == m {
				found = true
			}
		}
		if !found {
			t.Errorf("model %q missing from %v", m, c.Models)
		}
	}
	if c.Cheap != "claude-sonnet-5-5" {
		t.Errorf("Cheap = %q, want claude-sonnet-5-5", c.Cheap)
	}
	if !c.SupportsEffort() {
		t.Fatal("freehand catalog must support effort")
	}
	if want := []string{"low", "medium", "high", "xhigh", "max"}; !reflect.DeepEqual(c.Efforts, want) {
		t.Errorf("Efforts = %v, want %v", c.Efforts, want)
	}
	if c.EffortFlag != "--effort" {
		t.Errorf("EffortFlag = %q, want --effort", c.EffortFlag)
	}
}

func TestFreehandModelLister(t *testing.T) {
	if !AgentLister("freehand") {
		t.Fatal("freehand must list its own models")
	}
	opts := ParseFreehandModels("claude-opus-5-5  (Claude Opus 5.5)\nclaude-sonnet-5-5  (Claude Sonnet 5.5)\n\n")
	var ids []string
	for _, o := range opts {
		ids = append(ids, o.ID)
	}
	if want := []string{"claude-opus-5-5", "claude-sonnet-5-5"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if len(ParseFreehandModels("\n\n")) != 0 {
		t.Error("blank input must give no models")
	}
}

func TestFreehandNoUpdateGuard(t *testing.T) {
	for _, base := range []string{"freehand", "freehand-launch.sh"} {
		if g := GuardFor(base); !g.Empty() {
			t.Errorf("GuardFor(%q) = %+v, want empty", base, g)
		}
	}
}

func TestFreehandFamilyFromModel(t *testing.T) {
	if got := Family("freehand", "claude-opus-5-5"); got != FamilyAnthropic {
		t.Errorf("Family(freehand, claude-opus-5-5) = %q", got)
	}
	if got := Family("freehand", ""); got != "" {
		t.Errorf("Family(freehand, \"\") = %q, want empty", got)
	}
}
