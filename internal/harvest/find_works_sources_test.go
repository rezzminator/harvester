package harvest

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rezzminator/harvester/internal/testjail"
)

// TestFindWorksNamesAFailedSource: Semantic Scholar answers HTTP 429 while
// OpenAlex answers; the candidates stay, Semantic Scholar is named failed
// with its status, and a source that answered with nothing is named answered.
func TestFindWorksNamesAFailedSource(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.semanticscholar.org":
			return response(r, http.StatusTooManyRequests, "application/json", `{"message":"Too Many Requests"}`), nil
		case "api.openalex.org":
			return response(r, http.StatusOK, "application/json", `{"results":[
{"doi":"https://doi.org/10.1038/nature14539","display_name":"Deep learning","publication_year":2015}]}`), nil
		}
		return response(r, http.StatusOK, "application/json", `{}`), nil
	})}
	found, err := (&Resolver{Client: client, Clock: newPacingClock()}).FindWorksReport(context.Background(), "Deep learning", 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Candidates) == 0 {
		t.Fatalf("candidates = none, want OpenAlex's record kept")
	}
	status := map[string]WorkSource{}
	for _, source := range found.Sources {
		status[source.Name] = source
	}
	if got := status["Semantic Scholar"]; got.Status != SourceFailed || !strings.Contains(got.Error, "HTTP 429") {
		t.Fatalf("Semantic Scholar = %+v, want failed with HTTP 429 named; sources %+v", got, found.Sources)
	}
	if got := status["OpenAlex"]; got.Status != SourceAnswered || got.Results != 1 {
		t.Fatalf("OpenAlex = %+v, want answered with 1 result", got)
	}
	if got := status["Crossref"]; got.Status != SourceAnswered || got.Results != 0 {
		t.Fatalf("Crossref = %+v, want answered with no result — distinct from failed", got)
	}
}

// TestFindWorksEverySourceFailedIsAnError: no source answered, so the answer
// is an error naming each source, never an empty list.
func TestFindWorksEverySourceFailedIsAnError(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return response(r, http.StatusServiceUnavailable, "application/json", `{}`), nil
	})}
	candidates, err := (&Resolver{Client: client}).FindWorks(context.Background(), "Deep learning", 8)
	if err == nil {
		t.Fatalf("FindWorks = %+v, nil error; want every failed source named", candidates)
	}
	for _, name := range []string{"OpenAlex", "arXiv", "Crossref", "Semantic Scholar", "Open Library", "Project Gutenberg", "HTTP 503"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

// TestFindWorksAnswersWithinItsDeadline: Semantic Scholar sleeps past the
// deadline while OpenAlex and Crossref answer at once. The call returns
// without it, ranks the fast sources' records
// and names Semantic Scholar timed_out with the time it was given — a source
// still running is never silently dropped.
func TestFindWorksAnswersWithinItsDeadline(t *testing.T) {
	t.Parallel()
	// The fast sources answer in memory: the deadline leaves a loaded machine room to hear them.
	const deadline = 10 * time.Second
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.semanticscholar.org":
			<-release // past the deadline, deaf to cancellation
			return response(r, http.StatusOK, "application/json", `{"data":[]}`), nil
		case "api.openalex.org":
			return response(r, http.StatusOK, "application/json", `{"results":[
{"doi":"https://doi.org/10.1038/nature14539","display_name":"Deep learning","publication_year":2015}]}`), nil
		case "api.crossref.org":
			return response(r, http.StatusOK, "application/json", `{"message":{"items":[
{"DOI":"10.1000/deep","title":["Deep learning"],"issued":{"date-parts":[[2016]]}}]}}`), nil
		}
		return response(r, http.StatusOK, "application/json", `{}`), nil
	})}
	found, err := (&Resolver{Client: client}).searchLiteratureWithin(
		context.Background(),
		"Deep learning",
		8,
		"",
		deadline,
		searchLiteratureGrace,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(found.Candidates) != 2 || found.Candidates[0].Year != 2015 {
		t.Fatalf("candidates = %+v, want OpenAlex's and Crossref's records ranked, the earlier first", found.Candidates)
	}
	status := map[string]WorkSource{}
	for _, source := range found.Sources {
		status[source.Name] = source
	}
	got := status["Semantic Scholar"]
	if got.Status != SourceTimedOut || !strings.Contains(got.Error, deadline.String()) {
		t.Fatalf(
			"Semantic Scholar = %+v, want timed_out naming the %s it was given; sources %+v",
			got,
			deadline,
			found.Sources,
		)
	}
	if got := status["OpenAlex"]; got.Status != SourceAnswered || got.Results != 1 {
		t.Fatalf("OpenAlex = %+v, want answered with 1 result", got)
	}
}

// slowGutenbergClient answers every paper source and Open Library at once with
// one record each; Project Gutenberg answers only once the test ends, deaf to cancellation.
// slowHost, when set, is held the same way.
func slowGutenbergClient(t *testing.T, slowHost string) *http.Client {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == gutenbergHost || r.URL.Host == slowHost {
			<-release
			return response(r, http.StatusOK, "application/json", `{}`), nil
		}
		switch r.URL.Host {
		case "api.openalex.org":
			return response(r, http.StatusOK, "application/json", `{"results":[
{"doi":"https://doi.org/10.1038/nature14539","display_name":"Deep learning","publication_year":2015}]}`), nil
		case "api.crossref.org":
			return response(r, http.StatusOK, "application/json", `{"message":{"items":[
{"DOI":"10.1000/deep","title":["Deep learning"],"issued":{"date-parts":[[2016]]}}]}}`), nil
		}
		return response(r, http.StatusOK, "application/json", `{}`), nil
	})}
}

// TestFindWorksFinishesEarlyOnceTheCoreAnswered: the core answered at once and
// only Project Gutenberg runs long. The call returns within the core's time plus the
// grace, not at the deadline, and names Project Gutenberg timed_out with the
// early-finish text, apart from the deadline's.
func TestFindWorksFinishesEarlyOnceTheCoreAnswered(t *testing.T) {
	t.Parallel()
	const grace = 200 * time.Millisecond
	found, err := (&Resolver{Client: slowGutenbergClient(t, "")}).searchLiteratureWithin(
		context.Background(), "Deep learning", 1, "", testjail.HangLimit, grace)
	if err != nil {
		t.Fatal(err)
	}
	got := sourceNamed(found, "Project Gutenberg")
	if got.Status != SourceTimedOut || got.Error != searchLiteratureNotWaitedText {
		t.Fatalf("Project Gutenberg = %+v, want timed_out %q", got, searchLiteratureNotWaitedText)
	}
}

// TestFindWorksEarlyFinishFollowsTheKind: the core is the asked-for kind's
// sources. A slow source outside it is not waited for past the grace; a slow
// core source, or an "any" call short of limit candidates, holds the call to
// the deadline.
func TestFindWorksEarlyFinishFollowsTheKind(t *testing.T) {
	t.Parallel()
	const grace = 200 * time.Millisecond
	for _, tc := range []struct {
		name, kind, slowHost, slowSource, wantError string
		limit                                       int
		early                                       bool
	}{
		{"paper, slow Open Library", kindPaper, "openlibrary.org", "Open Library", searchLiteratureNotWaitedText, 8, true},
		{"paper, slow Crossref", kindPaper, "api.crossref.org", "Crossref", "deadline", 8, false},
		{"book, slow Project Gutenberg", kindBook, "", "Project Gutenberg", "deadline", 8, false},
		{"any, fewer than limit", "", "", "Project Gutenberg", "deadline", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// An early finish never reaches its deadline; a held call ends at it.
			deadline := 10 * time.Second
			if tc.early {
				deadline = testjail.HangLimit
			}
			start := time.Now()
			found, err := (&Resolver{Client: slowGutenbergClient(t, tc.slowHost)}).searchLiteratureWithin(
				context.Background(), "Deep learning", tc.limit, tc.kind, deadline, grace)
			elapsed := time.Since(start)
			if err != nil && tc.early {
				t.Fatal(err)
			}
			if !tc.early && elapsed < deadline {
				t.Fatalf("took %s, want the call held to the %s deadline", elapsed, deadline)
			}
			got := sourceNamed(found, tc.slowSource)
			if got.Status != SourceTimedOut || !strings.Contains(got.Error, tc.wantError) {
				t.Fatalf(
					"%s = %+v, want timed_out naming %q; sources %+v",
					tc.slowSource,
					got,
					tc.wantError,
					found.Sources,
				)
			}
		})
	}
}

func sourceNamed(found WorksFound, name string) WorkSource {
	for _, source := range found.Sources {
		if source.Name == name {
			return source
		}
	}
	return WorkSource{}
}

// TestSemanticScholarPaperWithNoFetchableIDKeepsItsPage: a matching paper with
// no DOI, arXiv id or open PDF is listed by its Semantic Scholar page.
func TestSemanticScholarPaperWithNoFetchableIDKeepsItsPage(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.semanticscholar.org" || !strings.Contains(r.URL.RawQuery, "url") {
			t.Errorf("request %s, want a Semantic Scholar search asking for the url field", r.URL)
		}
		return response(r, http.StatusOK, "application/json", `{"data":[
{"title":"Deep learning","year":2015,"externalIds":{"DOI":"10.1038/nature14539"}},
{"title":"Deep learning workshop notes","year":2016,"url":"https://www.semanticscholar.org/paper/abc123","externalIds":{}},
{"title":"Deep learning","year":2017,"externalIds":{}}]}`), nil
	})}
	got := (&Resolver{}).findSemanticScholar(context.Background(), client, "Deep learning", 8)
	handles := make([]string, 0, len(got))
	for _, candidate := range got {
		handles = append(handles, candidate.URL)
	}
	want := []string{"10.1038/nature14539", "https://www.semanticscholar.org/paper/abc123"}
	if !slices.Equal(handles, want) {
		t.Fatalf("handles = %q, want %q", handles, want)
	}
}

// TestSemanticScholarRateLimitIsTriedAgain: the pool callers without a key
// share answers 429 and lets the request through seconds later. The answer is
// ranked here and cut to the limit, and a configured key travels with it.
func TestSemanticScholarRateLimitIsTriedAgain(t *testing.T) {
	t.Parallel()
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if got := r.Header.Get("x-api-key"); got != "fixture-key" {
			t.Errorf("x-api-key = %q, want the configured key", got)
		}
		if requests < 3 {
			return response(r, http.StatusTooManyRequests, "application/json", `{}`), nil
		}
		return jsonResponse(r, `{"data":[
{"title":"Deep learning for the classification of plant leaves","externalIds":{"DOI":"10.1000/leaves"}},
{"title":"Deep learning","externalIds":{"DOI":"10.1000/cited"}},
{"title":"Deep learning","externalIds":{"DOI":"10.1000/less-cited"}}]}`), nil
	})}
	pacing := newPacingClock()
	resolver := &Resolver{Clock: pacing, SemanticScholarAPIKey: "fixture-key"}
	got := resolver.findSemanticScholar(context.Background(), client, "Deep learning", 2)
	if len(got) != 2 || got[0].URL != "10.1000/cited" || got[1].URL != "10.1000/less-cited" {
		t.Fatalf("candidates = %+v, want the two exact titles in the answer's order", got)
	}
	if want := []time.Duration{semanticScholarPause, semanticScholarPause}; !slices.Equal(pacing.sleeps, want) {
		t.Fatalf("pauses = %v, want %v", pacing.sleeps, want)
	}
}

// TestFindWorksCutsAfterTheKind: two papers rank before the book, and a call
// for one book still gets it.
func TestFindWorksCutsAfterTheKind(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.openalex.org":
			return jsonResponse(r, `{"results":[
{"doi":"https://doi.org/10.1000/a","display_name":"Moby Dick","publication_year":1950},
{"doi":"https://doi.org/10.1000/b","display_name":"Moby Dick","publication_year":1951}]}`), nil
		case gutenbergHost:
			return jsonResponse(r, gutenbergCatalogue(gutenbergWhales...)), nil
		}
		return jsonResponse(r, `{}`), nil
	})}
	for kind, want := range map[string]string{
		kindBook:  "https://www.gutenberg.org/cache/epub/3000/pg3000-images.html",
		kindPaper: "10.1000/a",
	} {
		found, err := (&Resolver{Client: client}).FindWorksReportFor(context.Background(), "Moby Dick", 1, kind)
		if err != nil || len(found.Candidates) != 1 || found.Candidates[0].URL != want {
			t.Errorf("%s = %+v, %v; want %s", kind, found.Candidates, err, want)
		}
	}
}
