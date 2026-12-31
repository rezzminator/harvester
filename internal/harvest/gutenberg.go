package harvest

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rezzminator/harvester/internal/atomicfile"
	"github.com/rezzminator/harvester/internal/obs"
)

// Project Gutenberg is searched in its own catalogue file, kept on disk: its
// robots.txt closes its search pages, and the Gutendex API over the same data
// stopped answering in September 2026.
const (
	gutenbergCatalogURL = "https://www.gutenberg.org/cache/epub/feeds/pg_catalog.csv.gz"
	// gutenbergCatalogMaxBody bounds the packed catalogue, 5.6 MB in December 2026.
	gutenbergCatalogMaxBody = 64 * 1024 * 1024
	// gutenbergCatalogMaxAge follows the file, which Gutenberg rebuilds weekly.
	gutenbergCatalogMaxAge = 7 * 24 * time.Hour
	// gutenbergRefreshTimeout is all a search waits for a newer catalogue while an older copy can answer it.
	gutenbergRefreshTimeout = 5 * time.Second
	// gutenbergRefreshPause keeps an older copy in use after a failed refresh.
	gutenbergRefreshPause = time.Hour
	// gutenbergWorksLimit keeps many editions of one book from filling a search_literature answer.
	gutenbergWorksLimit = 3
	// gutenbergResolveLimit bounds the copies ResolveBook tries for one title.
	gutenbergResolveLimit = 8
)

type gutenbergBook struct {
	id        int
	title     string
	authors   []string
	closeness float64
}

// url is the book's HTML text, which every text in the catalogue has.
func (book gutenbergBook) url() string {
	return fmt.Sprintf("https://www.gutenberg.org/cache/epub/%d/pg%d-images.html", book.id, book.id)
}

// gutenbergSearch is the books whose title and authors hold every word of
// query, the closest title first, then the oldest catalogue number.
func (r *Resolver) gutenbergSearch(ctx context.Context, query string, limit int) ([]gutenbergBook, error) {
	path := r.GutenbergCatalog
	stored, age := r.storedGutenbergCatalog(ctx, path)
	if stored != nil && age < gutenbergCatalogMaxAge {
		books, err := searchGutenbergCatalog(stored, query, limit)
		if err == nil {
			return books, nil
		}
		obs.Logger(ctx).Warn("harvest.gutenberg_catalog", "path", path, obs.FieldErr, err.Error())
		stored = nil // unreadable: fetched again
	}
	fetchCtx := ctx
	if stored != nil {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, gutenbergRefreshTimeout)
		defer cancel()
	}
	packed, err := r.fetchGutenbergCatalog(fetchCtx)
	var books []gutenbergBook
	if err == nil {
		books, err = searchGutenbergCatalog(packed, query, limit)
	}
	if err != nil {
		if stored == nil {
			return nil, err
		}
		obs.Logger(ctx).Warn("harvest.gutenberg_catalog", "path", path, "age", age.String(), obs.FieldErr, err.Error())
		retryAt := r.nowClock().Now().Add(gutenbergRefreshPause - gutenbergCatalogMaxAge)
		if touchErr := os.Chtimes(path, retryAt, retryAt); touchErr != nil {
			obs.Logger(ctx).Warn("harvest.gutenberg_catalog", "path", path, obs.FieldErr, touchErr.Error())
		}
		return searchGutenbergCatalog(stored, query, limit)
	}
	if path != "" {
		if err := atomicfile.Write(path, packed, 0o600); err != nil {
			obs.Logger(ctx).Warn("harvest.gutenberg_catalog", "path", path, obs.FieldErr, err.Error())
		}
	}
	return books, nil
}

// storedGutenbergCatalog is the catalogue kept at path with its age, or nil.
func (r *Resolver) storedGutenbergCatalog(ctx context.Context, path string) ([]byte, time.Duration) {
	if path == "" {
		return nil, 0
	}
	info, err := os.Stat(path)
	var packed []byte
	if err == nil {
		packed, err = os.ReadFile(path)
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			obs.Logger(ctx).Warn("harvest.gutenberg_catalog", "path", path, obs.FieldErr, err.Error())
		}
		return nil, 0
	}
	return packed, r.nowClock().Now().Sub(info.ModTime())
}

func (r *Resolver) fetchGutenbergCatalog(ctx context.Context) ([]byte, error) {
	response, err := gatewayAttempt(ctx, gatewayRequest{
		url:              gutenbergCatalogURL,
		client:           r.client(),
		ua:               contextualUA(ctx),
		max:              gutenbergCatalogMaxBody,
		policy:           gatewayNoEscalate,
		oversizeTruncate: false,
	})
	if err != nil {
		return nil, err
	}
	if response.status >= 400 {
		return nil, httpStatusError(response.status)
	}
	return response.body, nil
}

// searchGutenbergCatalog reads the packed catalogue row by row: 90,000 rows
// take about a quarter of a second, so none is held between searches.
func searchGutenbergCatalog(packed []byte, query string, limit int) ([]gutenbergBook, error) {
	unpacked, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, fmt.Errorf("unpack the Project Gutenberg catalogue: %w", err)
	}
	rows := csv.NewReader(unpacked)
	rows.ReuseRecord = true
	rows.LazyQuotes = true
	header, err := rows.Read()
	if err != nil {
		return nil, fmt.Errorf("read the Project Gutenberg catalogue: %w", err)
	}
	id, kind := slices.Index(header, "Text#"), slices.Index(header, "Type")
	title, authors := slices.Index(header, "Title"), slices.Index(header, "Authors")
	if min(id, kind, title, authors) < 0 {
		return nil, fmt.Errorf("the Project Gutenberg catalogue has other columns: %q", header)
	}
	wanted := titleTokens(query)
	books := []gutenbergBook{}
	for {
		row, err := rows.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the Project Gutenberg catalogue: %w", err)
		}
		if len(wanted) == 0 || row[kind] != "Text" || !holdsWords(row[title]+" "+row[authors], wanted) {
			continue
		}
		number, err := strconv.Atoi(row[id])
		if err != nil {
			return nil, fmt.Errorf("read the Project Gutenberg catalogue: %w", err)
		}
		name := strings.Join(strings.Fields(row[title]), " ")
		books = append(books, gutenbergBook{
			id: number, title: name, authors: gutenbergAuthors(row[authors]), closeness: titleSimilarity(query, name),
		})
	}
	slices.SortStableFunc(books, func(a, b gutenbergBook) int {
		switch {
		case a.closeness > b.closeness:
			return -1
		case a.closeness < b.closeness:
			return 1
		}
		return a.id - b.id
	})
	return books[:min(len(books), limit)], nil
}

// holdsWords reports whether text holds every wanted word whole. The plain
// search first spares almost every row the split into words.
func holdsWords(text string, wanted map[string]bool) bool {
	low := strings.ToLower(text)
	for word := range wanted {
		if !strings.Contains(low, word) {
			return false
		}
	}
	words := titleTokens(low)
	for word := range wanted {
		if !words[word] {
			return false
		}
	}
	return true
}

// gutenbergAuthorDates is what follows a name: "Melville, Herman, 1819-1891".
var gutenbergAuthorDates = regexp.MustCompile(`,[^,]*\d[^,]*$`)

func gutenbergAuthors(field string) []string {
	names := []string{}
	for name := range strings.SplitSeq(field, ";") {
		if name = gutenbergAuthorDates.ReplaceAllString(strings.TrimSpace(name), ""); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func (r *Resolver) findGutenberg(ctx context.Context, query string, _ int) ([]Candidate, error) {
	books, err := r.gutenbergSearch(ctx, query, gutenbergWorksLimit)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(books))
	for _, book := range books {
		out = append(out, Candidate{
			URL:     book.url(),
			Source:  sourceGutenberg,
			Kind:    kindBook,
			Title:   book.title,
			Authors: formatAuthors(book.authors),
			Free:    accessPublic,
			Match:   roundMatch(titleMatch(query, book.title)),
		})
	}
	return out, nil
}
