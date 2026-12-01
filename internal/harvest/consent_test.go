package harvest

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// TestWithoutConsentMarkupDropsOnlyConsentContainers: every consent manager's
// container goes, the page's own content and a lookalike name stay.
//
// A page nested deeper than html.Parse's 512-element open stack, as real
// pages are, is stripped the same way.
func TestWithoutConsentMarkupDropsOnlyConsentContainers(t *testing.T) {
	t.Parallel()
	const content = `<article class="trusted-content">KEEP-ARTICLE</article>` +
		`<div id="onetrust-consent-sdk">VENDOR-ONETRUST<div>nested</div></div><div class="qc-cmp2-container">VENDOR-TCF</div>` +
		`<input class="cookie-consent-toggle" type="checkbox">KEEP-AFTER-VOID` +
		`<div id="sp_message_container_1"><iframe></iframe>VENDOR-SP</div>`
	deep := strings.Repeat("<div>", 600)
	for name, page := range map[string]string{
		"shallow": `<html><body>` + content + `</body></html>`,
		"deep":    `<html><body>` + deep + content + strings.Repeat("</div>", 600) + `</body></html>`,
	} {
		got := string(withoutConsentMarkup([]byte(page)))
		for _, gone := range []string{"VENDOR-ONETRUST", "VENDOR-TCF", "VENDOR-SP", "cookie-consent-toggle"} {
			if strings.Contains(got, gone) {
				t.Fatalf("%s page: consent container %s kept: …%.400s", name, gone, got[strings.Index(got, "<article"):])
			}
		}
		for _, kept := range []string{"KEEP-ARTICLE", "KEEP-AFTER-VOID"} {
			if !strings.Contains(got, kept) {
				t.Fatalf("%s page: the page's own content %s was dropped: %.400s", name, kept, got)
			}
		}
	}
	plain := []byte("<html><body>no banner here</body></html>")
	if !bytes.Equal(withoutConsentMarkup(plain), plain) {
		t.Fatal("a page with no consent markup was rewritten")
	}
}

// TestIsChallengeStillSeesAWallBesideAConsentBanner: stripping consent
// markup never hides a real wall on the same page.
func TestIsChallengeStillSeesAWallBesideAConsentBanner(t *testing.T) {
	t.Parallel()
	page := `<html><body><div id="onetrust-consent-sdk">cookies</div>` +
		`<div id="cf-wrapper">Checking your browser before accessing</div></body></html>`
	if !isChallenge([]byte(page), http.StatusForbidden) {
		t.Fatal("a Cloudflare wall beside a consent banner was not judged a wall")
	}
}
