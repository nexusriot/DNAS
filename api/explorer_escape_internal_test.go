package api

import (
	"regexp"
	"strings"
	"testing"
)

// An address on the chain is any string up to 90 bytes until the
// checkedaddresses upgrade is active, so every chain-derived string the
// explorer puts into innerHTML is attacker-controlled. The page used to splice
// short(tx.to) in raw and to build an inline onclick from a rich-list address
// with an esc() that left quotes alone: a transaction was enough to run script
// in the node's own origin, where the wallet's /send lives.
func TestExplorerEscapesChainStrings(t *testing.T) {
	page := string(explorerHTML)

	esc := regexp.MustCompile(`(?m)^const esc = .*$`).FindString(page)
	for _, ch := range []string{`"`, `'`, "`", "<", ">", "&"} {
		if !strings.Contains(strings.SplitN(esc, "/g", 2)[0], ch) {
			t.Errorf("esc() does not escape %q: %s", ch, esc)
		}
	}

	// short() only truncates. Its result reaches HTML either through esc() or
	// through a sink that escapes for it (the chips row).
	raw := regexp.MustCompile(`short\(`)
	for i, line := range strings.Split(page, "\n") {
		for _, loc := range raw.FindAllStringIndex(line, -1) {
			before := line[:loc[0]]
			switch {
			case strings.HasSuffix(before, "esc("), strings.HasPrefix(line, "const short ="):
			case strings.Contains(line, `["tip", short(info.tip`):
			default:
				t.Errorf("explorer.html:%d uses short() without esc(): %s", i+1, strings.TrimSpace(line))
			}
		}
	}

	// No handler is assembled from data: a quote in the data ends the attribute.
	if m := regexp.MustCompile(`on[a-z]+="[^"]*\$\{`).FindString(page); m != "" {
		t.Errorf("explorer builds an inline event handler from interpolated data: %s", m)
	}
	if !strings.Contains(page, `data-addr="${esc(e.address)}"`) {
		t.Error("the rich-list link no longer carries its address in an escaped data attribute")
	}
}
