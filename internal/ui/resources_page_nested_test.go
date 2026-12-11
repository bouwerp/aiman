package ui

import (
	"encoding/json"
	"testing"
)

func TestResourcesPageReadsNestedConfigured(t *testing.T) {
	for _, body := range []string{
		`{"session":{"memory_high":10000000000},"configured":{"session":{"memory_high":"12G","memory_max":"20G"},"sessions_slice":{"memory_high":""}},"sessions_slice":{"derived":true}}`,
		`{"session":{"memory_high":10000000000},"configured":{"session":{"MemoryHigh":"12G","MemoryMax":"20G"},"sessions_slice":{"MemoryHigh":""}},"sessions_slice":{"derived":true}}`,
	} {
		var s resSettings
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			t.Fatal(err)
		}
		v := &resourcesPageView{settings: s}
		if v.fieldValue(resFieldHigh) != "12G" || v.fieldValue(resFieldMax) != "20G" {
			t.Fatalf("got %q %q", v.fieldValue(resFieldHigh), v.fieldValue(resFieldMax))
		}
		if v.fieldValue(resFieldSlice) != "derived" {
			t.Fatalf("slice %q", v.fieldValue(resFieldSlice))
		}
	}
}
