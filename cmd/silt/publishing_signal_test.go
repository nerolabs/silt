package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/node"
)

// TestTheOperatorIsToldWhenPublishingOpens: a network that names fewer issuers than a token needs
// signatures says, on the daemon's console and on the status page, that publishing is not open yet,
// with both counts and what opens it. CONTROL: once it names enough, the console says open and the
// page shows no notice; a network whose publishes need no token, or a status with no chain, shows
// none either.
func TestTheOperatorIsToldWhenPublishingOpens(t *testing.T) {
	closed := publishingLine(node.PublishingReadiness{Needed: 2, Issuers: 1})
	for _, want := range []string{"not open yet", "needs 2 issuer signature", "only 1 validator(s) can issue so far", "before it bonds"} {
		if !strings.Contains(closed, want) {
			t.Fatalf("the not-open line must say %q: %s", want, closed)
		}
	}
	open := publishingLine(node.PublishingReadiness{Needed: 2, Issuers: 2, Open: true})
	if !strings.HasPrefix(open, "publishing: open") || strings.Contains(open, "not open") {
		t.Fatalf("CONTROL FAILED: the open line must say open: %s", open)
	}

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node is required to run the status-page gate (cmd/silt/ui/render.js): %v", err)
	}
	script := `
const r = require(require("path").resolve(process.argv[1]));
console.log(JSON.stringify({
  closed: r.publishingNotice({ chain: { publishing: { needed: 2, issuers: 1, open: false } } }),
  open: r.publishingNotice({ chain: { publishing: { needed: 2, issuers: 2, open: true } } }),
  untokened: r.publishingNotice({ chain: { publishing: { needed: 0, issuers: 0, open: true } } }),
  nochain: r.publishingNotice({}),
  nothing: r.publishingNotice(null),
}));`
	cmd := exec.Command(nodeBin, "-e", script, filepath.Join("ui", "render.js"))
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render.js threw on the publishing fixtures: %v\n%s", err, raw)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	for _, want := range []string{"not open yet", "needs 2 issuer signatures", "only 1 validators can issue so far"} {
		if !strings.Contains(got["closed"], want) {
			t.Fatalf("the status page's notice must say %q: %q", want, got["closed"])
		}
	}
	for _, k := range []string{"open", "untokened", "nochain", "nothing"} {
		if got[k] != "" {
			t.Fatalf("CONTROL FAILED: %s must show no notice, showed %q", k, got[k])
		}
	}
}
