package agent

import (
	"reflect"
	"testing"
)

func TestParseOpenCodeModels(t *testing.T) {
	out := "opencode-go/glm-5.3\nopencode-go/gpt-6-luna\n" +
		`{"providers":{"aiman-p4":{"models":{"Qwen3.6":{"name":"Qwen 3.6"},"a":{}}},"user":{"models":{"x":{}}}},"lean":["aiman-p4"]}`
	var ids []string
	for _, o := range ParseOpenCodeModels(out) {
		ids = append(ids, o.ID)
	}
	want := []string{"opencode-go/glm-5.3", "opencode-go/gpt-6-luna", "aiman-p4/Qwen3.6", "aiman-p4/a"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestParseOpenCodeModelsWithoutListingOrFile(t *testing.T) {
	if got := ParseOpenCodeModels(`{"providers":{"aiman-p4":{"models":{"m":{}}}}}`); len(got) != 1 || got[0].ID != "aiman-p4/m" {
		t.Fatalf("file only = %+v", got)
	}
	if got := ParseOpenCodeModels("opencode-go/glm-5.3\n"); len(got) != 1 {
		t.Fatalf("listing only = %+v", got)
	}
}
