package harvest

import (
	"context"
	"net/http"
	"testing"
)

func TestMergeWorks(t *testing.T) {
	t.Parallel()
	paper := func(url, title, authors string, year int) Candidate {
		return Candidate{URL: url, Kind: kindPaper, Title: title, Authors: authors, Year: year}
	}
	book := func(url string, year int) Candidate {
		return Candidate{URL: url, Kind: kindBook, Title: "Moby Dick", Authors: "Herman Melville", Year: year}
	}
	for name, test := range map[string]struct {
		in   []Candidate
		want []string
	}{
		"conference and preprint": {[]Candidate{
			paper("10.18653/v1/2024.eacl-demo.16", "RAGAs: Automated Evaluation", "Shahul Es et al.", 2024),
			paper("10.48550/arXiv.2309.15217", "Ragas - automated evaluation", "Shahul Es, J. James", 2023),
		}, []string{"10.18653/v1/2024.eacl-demo.16"}},
		"one DOI in two cases": {[]Candidate{
			paper("10.48550/arxiv.2005.11401", "A", "", 0), paper("10.48550/arXiv.2005.11401", "B", "", 0),
		}, []string{"10.48550/arxiv.2005.11401"}},
		"arXiv page and DOI, another version": {[]Candidate{
			paper("https://arxiv.org/pdf/2305.06983v2", "A", "", 2023), paper("10.48550/arXiv.2305.06983", "A", "Z. Jiang", 2023),
		}, []string{"https://arxiv.org/pdf/2305.06983v2"}},
		"one title, other authors": {[]Candidate{
			paper("10.1/a", "Deep learning", "Yann LeCun", 2015), paper("10.1/b", "Deep Learning", "Nicole Rusk", 2015),
		}, []string{"10.1/a", "10.1/b"}},
		"one title, no author": {[]Candidate{
			paper("10.1/a", "Deep learning", "", 2015), paper("10.1/b", "Deep Learning", "", 2015),
		}, []string{"10.1/a", "10.1/b"}},
		"one title and author, years apart": {[]Candidate{
			paper("10.1/a", "Annual report", "A. Smith", 2001), paper("10.1/b", "Annual report", "A. Smith", 2010),
		}, []string{"10.1/a", "10.1/b"}},
		"editions of a book": {
			[]Candidate{book("isbn:1", 1976), book("isbn:2", 1976)}, []string{"isbn:1", "isbn:2"},
		},
		"paper and book": {
			[]Candidate{book("isbn:1", 1851), paper("10.1/a", "Moby Dick", "Herman Melville", 1851)}, []string{"isbn:1", "10.1/a"},
		},
	} {
		got := mergeWorks(test.in)
		if len(got) != len(test.want) {
			t.Errorf("%s = %+v, want %v", name, got, test.want)
			continue
		}
		for i, url := range test.want {
			if got[i].URL != url {
				t.Errorf("%s = %+v, want %v", name, got, test.want)
			}
		}
	}
}

// TestFindWorksListsAWorkOnce: three sources know one paper under three
// handles; it takes one place, so the next work is within the limit.
func TestFindWorksListsAWorkOnce(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.openalex.org":
			return jsonResponse(r, `{"results":[
{"doi":"https://doi.org/10.1000/conf","display_name":"Active Retrieval","publication_year":2023,"open_access":{"oa_status":"gold"},"authorships":[{"author":{"display_name":"Zhengbao Jiang"}}]},
{"doi":"https://doi.org/10.1000/next","display_name":"Active Retrieval Revisited","publication_year":2024}]}`), nil
		case "api.crossref.org":
			return jsonResponse(r, `{"message":{"items":[{"DOI":"10.48550/arXiv.2305.06983","title":["Active retrieval"],"author":[{"given":"Zhengbao","family":"Jiang"}],"issued":{"date-parts":[[2023]]}}]}}`), nil
		case "export.arxiv.org":
			return response(r, http.StatusOK, "application/atom+xml", `<feed><entry><title>Active Retrieval</title><id>http://arxiv.org/abs/2305.06983v2</id><author><name>Zhengbao Jiang</name></author></entry></feed>`), nil
		}
		return jsonResponse(r, `{}`), nil
	})}
	found, err := (&Resolver{Client: client}).FindWorksReportFor(context.Background(), "Active Retrieval", 2, kindPaper)
	if err != nil || len(found.Candidates) != 2 ||
		found.Candidates[0].URL != "10.1000/conf" || found.Candidates[1].URL != "10.1000/next" {
		t.Fatalf("found = %+v, %v; want the paper once, then the next work", found.Candidates, err)
	}
}
