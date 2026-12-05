package design

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtifactPageInlinesMarkdownSafely(t *testing.T) {
	page := string(ArtifactPage([]byte("# T\n\n</script><b>x</b>"), "a <b> title"))
	if strings.Contains(page, "</script><b>") {
		t.Fatal("markdown closes the script element")
	}
	if !strings.Contains(page, "<title>a &lt;b&gt; title</title>") {
		t.Fatal("title not escaped")
	}
	for _, want := range []string{`href="kit/theme.css"`, `src="kit/kit.js"`, `className = "status"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// The pill script runs in node against a tiny DOM stub: a labelled meta line
// becomes pills, an unlabelled one stays a meta paragraph.
func TestArtifactPageMetaPills(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page := string(ArtifactPage(nil, "t"))
	i := strings.Index(page, "function pills(p)")
	j := strings.Index(page[i:], "\n  }\n")
	fn := page[i : i+j+4]
	script := fn + `
function para(html) {
  return { innerHTML: html, cls: [], replaced: null,
    classList: { add(c) { this.owner.cls.push(c); } },
    replaceWith(n) { this.replaced = n; } };
}
global.document = { createElement() { return { className: "", innerHTML: "" }; } };
const cases = [
  ["<strong>Rev:</strong> 3 · <strong>Size:</strong> project · <strong>Status:</strong> draft", true],
  ["<strong>Revision:</strong> 7 · <strong>Size:</strong> project · <strong>Status:</strong> in review", true],
  ["<strong>Rev 6</strong> · project · in review", false],
];
for (const [html, want] of cases) {
  const p = para(html); p.classList.owner = p;
  const got = pills(p);
  if (got !== want) { console.log("FAIL", html, got); process.exit(1); }
  if (got) {
    const out = p.replaced.innerHTML;
    if ((out.match(/class="pill/g) || []).length !== 3) { console.log("FAIL count", out); process.exit(1); }
    if (html.includes("draft") && !out.includes('class="pill off"')) { console.log("FAIL off", out); process.exit(1); }
  }
}
console.log("ok");
`
	f := filepath.Join(t.TempDir(), "pills.js")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, f).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ok") {
		t.Fatalf("pills: %v\n%s", err, out)
	}
}
