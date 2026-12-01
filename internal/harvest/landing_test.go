package harvest

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// landingArticle is a page long enough for the ladder to store.
var landingArticle = strings.Repeat("The hotel sits on the square, its rooms facing the gardens and the "+
	"quiet street behind them, a short walk from the river.\n\n", 8)

// landingHarvester is a Harvester whose HTTP rungs are served by origin; any
// archive call fails the test.
func landingHarvester(t *testing.T, origin roundTripFunc) *Harvester {
	t.Helper()
	archive := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		t.Errorf("an archive was asked for %s", request.URL)
		return response(request, http.StatusServiceUnavailable, "text/plain", "busy"), nil
	})
	converter := &browserSpyConverter{convertFn: func(_ context.Context, _, _ string, body []byte) (string, error) {
		if strings.Contains(string(body), "Access Denied") {
			return "Access Denied", nil
		}
		return landingArticle, nil
	}}
	return mustNew(t, Options{
		CacheDir:    t.TempDir(),
		Client:      &http.Client{Transport: origin},
		Chrome:      &http.Client{Transport: origin},
		OA:          &http.Client{Transport: archive},
		Converter:   converter,
		BrowserRung: browserOff(),
		Clock:       newPacingClock(),
	})
}

// redirectingOrigin answers every address in hops with a 302 to its value and
// any other address with the article page.
func redirectingOrigin(hops map[string]string) roundTripFunc {
	return func(request *http.Request) (*http.Response, error) {
		if next, ok := hops[request.URL.String()]; ok {
			answer := response(request, http.StatusFound, "text/html", "")
			answer.Header.Set("Location", next)
			return answer, nil
		}
		return response(request, http.StatusOK, "text/html; charset=utf-8",
			"<html><body><article>"+landingArticle+"</article></body></html>"), nil
	}
}

// TestSamePageRedirectsPassSilently: a redirect to the same page — http to
// https, www, a trailing slash, a locale prefix, tracking parameters, a slug
// after an id — is the page, stored with no note; the rung's final address is
// classified, never assumed.
func TestSamePageRedirectsPassSilently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ requested, final string }{
		{"http://lobste.rs/s/mroowi", "https://lobste.rs/s/mroowi"},
		{"https://example.com/news/story", "https://www.example.com/news/story/"},
		{"https://shop.example.com/item/42", "https://shop.example.com/en-us/item/42?utm_source=feed"},
		{"https://superuser.com/questions/209437", "https://superuser.com/questions/209437/how-do-i-scroll-in-tmux"},
		{"https://example.com/docs/", "https://example.com/docs/index.html"},
	} {
		if got := classifyLanding(ctx, tc.requested, tc.final); got != landedSame {
			t.Errorf("%s -> %s is classified %d, want the same page", tc.requested, tc.final, got)
		}
	}
	const requested = "https://hotels.example.com/hotel/fr/ritz-paris.html"
	h := landingHarvester(t, redirectingOrigin(map[string]string{
		requested: "https://www.hotels.example.com/hotel/fr/ritz-paris.html/?label=gen173nr",
	}))
	result := h.FetchWithOptions(ctx, requested, FetchOptions{Refresh: true})
	if result.Error != "" || result.Partial != "" {
		t.Fatalf("a same-page redirect was not stored clean: error %q, partial %q", result.Error, result.Partial)
	}
}

// TestRedirectToAnotherPageIsNamed: an address the site redirects to another
// of its pages (a dead hotel slug to the city's search results) is stored
// naming both addresses, never silently under the requested one.
func TestRedirectToAnotherPageIsNamed(t *testing.T) {
	t.Parallel()
	const requested = "https://hotels.example.com/hotel/fr/ritz-paris.html"
	h := landingHarvester(t, redirectingOrigin(map[string]string{
		requested: "https://hotels.example.com/searchresults.html?dest_id=-1456928;dest_type=city",
	}))
	result := h.FetchWithOptions(context.Background(), requested, FetchOptions{Refresh: true})
	want := "the site redirected " + requested +
		" to https://hotels.example.com/searchresults.html — a different page (the requested page may no longer exist)"
	if result.Error != "" || !strings.Contains(result.Partial, want) {
		t.Fatalf("the redirect was not named: error %q, partial %q, want %q", result.Error, result.Partial, want)
	}
}

// TestRedirectToLoginIsANamedFailure: an address redirecting to a login page
// (or the site's home) is no page: the fetch fails naming the redirect, and no
// reader or archive copy stands in for it.
func TestRedirectToLoginIsANamedFailure(t *testing.T) {
	t.Parallel()
	const requested = "https://hotels.example.com/hotel/fr/ritz-paris.html"
	for _, tc := range []struct{ landing, want string }{
		{"https://account.hotels.example.com/auth/oauth2?client_id=placeholder", "— a login page"},
		{"https://hotels.example.com/index.html?label=gen173nr", "— the site's home page"},
	} {
		h := landingHarvester(t, redirectingOrigin(map[string]string{requested: tc.landing}))
		result := h.FetchWithOptions(context.Background(), requested, FetchOptions{Refresh: true})
		if result.Error == "" || result.Path != "" {
			t.Fatalf("a redirect to %s was stored (partial %q)", tc.landing, result.Partial)
		}
		if !strings.Contains(result.Error, "the site redirected "+requested) ||
			!strings.Contains(result.Error, tc.want) {
			t.Fatalf("the failure does not name the redirect to %s: %q", tc.landing, result.Error)
		}
	}
}

// TestRedirectToLoginIsClassifiedAsLogin: a fetch refused because the site
// redirected to a login page carries the login kind, never the unclassified
// one, and its public text says the page needs a signed-in visitor.
func TestRedirectToLoginIsClassifiedAsLogin(t *testing.T) {
	t.Parallel()
	const requested = "https://members.example.com/events/7031141634369056768"
	const landing = "https://members.example.com/uas/login?session_redirect=https%3A%2F%2Fmembers.example.com%2Fevents%2F7031141634369056768"
	h := landingHarvester(t, redirectingOrigin(map[string]string{requested: landing}))
	result := h.FetchWithOptions(context.Background(), requested, FetchOptions{Refresh: true})
	if result.Error == "" || result.Path != "" {
		t.Fatalf("a redirect to %s was stored (partial %q)", landing, result.Partial)
	}
	if result.ErrorKind != errorKindLogin {
		t.Fatalf("the login redirect's kind is %q, want %q: %q", result.ErrorKind, errorKindLogin, result.Error)
	}
	public := PublicFailureMessage(result)
	if strings.Contains(public, "could not classify") {
		t.Fatalf("the public message calls the login redirect unclassified: %q", public)
	}
	for _, want := range []string{"sign-in", "never signs in"} {
		if !strings.Contains(public, want) {
			t.Fatalf("the public message lacks %q: %q", want, public)
		}
	}
}
