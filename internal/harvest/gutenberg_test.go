package harvest

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	gutenbergHost   = "www.gutenberg.org"
	gutenbergHeader = "Text#,Type,Issued,Title,Language,Authors,Subjects,LoCC,Bookshelves\n"
)

// gutenbergCatalogue is a packed catalogue of rows, as Project Gutenberg serves it.
func gutenbergCatalogue(rows ...string) string {
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	_, err := writer.Write([]byte(gutenbergHeader + strings.Join(rows, "\n") + "\n"))
	if closeErr := writer.Close(); err != nil || closeErr != nil {
		panic("pack the catalogue fixture")
	}
	return packed.String()
}

var gutenbergWhales = []string{
	`15,Text,1991-05-01,"Moby-Dick; or, The Whale",en,"Melville, Herman, 1819-1891",,,`,
	`9147,Sound,2003-01-01,Moby Dick,en,"Melville, Herman, 1819-1891",,,`,
	"2701,Text,2001-07-01,\"Moby Dick;\nOr, The Whale\",en,\"Melville, Herman, 1819-1891; Kent, Rockwell\",,,",
	`500,Text,1999-01-01,Mobys Dickens,en,"Someone, Else",,,`,
	`3000,Text,2001-08-01,Moby Dick,en,"Melville, Herman, 1819-1891",,,`,
}

func TestGutenbergSearchRanksTextsHoldingEveryWord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		query string
		limit int
		want  []int
	}{
		{"moby dick", 8, []int{3000, 15, 2701}},
		{"moby dick", 1, []int{3000}},
		{"Moby Dick Melville", 8, []int{3000, 15, 2701}},
		{"moby dick rockwell", 8, []int{2701}},
		{"moby shark", 8, []int{}},
		{"", 8, []int{}},
	} {
		books, err := searchGutenbergCatalog([]byte(gutenbergCatalogue(gutenbergWhales...)), tc.query, tc.limit)
		if err != nil {
			t.Fatal(err)
		}
		got := []int{}
		for _, book := range books {
			got = append(got, book.id)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q limit %d = %v, want %v", tc.query, tc.limit, got, tc.want)
		}
	}
}

func TestFindGutenbergNamesTheBook(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return response(r, http.StatusOK, "application/gzip", gutenbergCatalogue(gutenbergWhales[2])), nil
	})}
	got, err := (&Resolver{Client: client}).findGutenberg(context.Background(), "moby dick", 8)
	if err != nil || len(got) != 1 {
		t.Fatalf("findGutenberg = %+v, %v; want one book", got, err)
	}
	book := got[0]
	if book.URL != "https://www.gutenberg.org/cache/epub/2701/pg2701-images.html" ||
		book.Title != "Moby Dick; Or, The Whale" || book.Authors != "Melville, Herman, Kent, Rockwell" {
		t.Fatalf("book = %+v", book)
	}
}

// TestGutenbergCatalogueIsKeptAndRefreshed walks one kept file through its
// life: fetched once, reused for a week, kept in use when a refresh fails and
// then left alone for an hour, replaced once a refresh succeeds.
func TestGutenbergCatalogueIsKeptAndRefreshed(t *testing.T) {
	t.Parallel()
	fetched, status, rows := 0, http.StatusOK, gutenbergWhales[:1]
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		fetched++
		return response(r, status, "application/gzip", gutenbergCatalogue(rows...)), nil
	})}
	pacing := &pacingClock{stepping: true, at: time.Now()}
	resolver := &Resolver{
		Client: client, Clock: pacing,
		GutenbergCatalog: filepath.Join(t.TempDir(), "gutenberg", "pg_catalog.csv.gz"),
	}
	search := func(step string, wantFetched, wantID int) {
		t.Helper()
		books, err := resolver.gutenbergSearch(context.Background(), "moby dick", 1)
		if err != nil || len(books) != 1 || books[0].id != wantID || fetched != wantFetched {
			t.Fatalf("%s: books %+v, error %v, fetched %d; want book %d, fetched %d",
				step, books, err, fetched, wantID, wantFetched)
		}
	}
	search("first", 1, 15)
	search("kept", 1, 15)
	pacing.advance(6 * 24 * time.Hour)
	search("six days old", 1, 15)
	pacing.advance(2 * 24 * time.Hour)
	status = http.StatusServiceUnavailable
	search("refresh fails", 2, 15)
	search("within the pause", 2, 15)
	pacing.advance(2 * time.Hour)
	status, rows = http.StatusOK, gutenbergWhales[4:]
	search("refreshed", 3, 3000)
}

func TestGutenbergBrokenCatalogueIsFetchedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pg_catalog.csv.gz")
	if err := os.WriteFile(path, []byte("<html>not a catalogue"), 0o600); err != nil {
		t.Fatal(err)
	}
	status := http.StatusServiceUnavailable
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return response(r, status, "application/gzip", gutenbergCatalogue(gutenbergWhales...)), nil
	})}
	resolver := &Resolver{Client: client, GutenbergCatalog: path}
	if books, err := resolver.gutenbergSearch(context.Background(), "moby dick", 1); err == nil ||
		!strings.Contains(err.Error(), "503") {
		t.Fatalf("broken file, failed fetch = %+v, %v; want HTTP 503 named", books, err)
	}
	status = http.StatusOK
	if books, err := resolver.gutenbergSearch(context.Background(), "moby dick", 1); err != nil || len(books) != 1 {
		t.Fatalf("broken file = %+v, %v; want it fetched again", books, err)
	}
	if kept, err := os.ReadFile(path); err != nil || !bytes.HasPrefix(kept, []byte{0x1f, 0x8b}) {
		t.Fatalf("the broken file was not replaced (%v)", err)
	}
}
