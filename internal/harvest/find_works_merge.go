package harvest

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// mergeWorks keeps one record of each work: the first in the order given, its
// blank authors, year and access filled from the records it stands for.
func mergeWorks(candidates []Candidate) []Candidate {
	kept := make([]Candidate, 0, len(candidates))
	groups := [][]workKey{}
	for _, candidate := range candidates {
		key := workKeyOf(candidate)
		at := slices.IndexFunc(groups, func(group []workKey) bool { return slices.ContainsFunc(group, key.sameWork) })
		if at < 0 {
			kept, groups = append(kept, candidate), append(groups, []workKey{key})
			continue
		}
		groups[at] = append(groups[at], key)
		work := &kept[at]
		if work.Authors == "" {
			work.Authors = candidate.Authors
		}
		if work.Year == 0 {
			work.Year = candidate.Year
		}
		if work.Free == "" {
			work.Free = candidate.Free
		}
	}
	return kept
}

// workKey is what tells whether two records name one work.
type workKey struct {
	id, title, author string
	year              int
	book              bool
}

// preprintYears is how far a paper's publication may trail its preprint.
const preprintYears = 2

// sameWork holds for one identifier, or for two papers with the same whole
// title and first author at most preprintYears apart. A shared title alone is
// two works ("Deep learning"), and a book's editions stay apart.
func (key workKey) sameWork(other workKey) bool {
	if key.id == other.id {
		return true
	}
	if key.book || other.book || key.title == "" || key.author == "" || key.year == 0 || other.year == 0 {
		return false
	}
	return key.title == other.title && key.author == other.author &&
		max(key.year, other.year)-min(key.year, other.year) <= preprintYears
}

var arxivVersion = regexp.MustCompile(`v\d+$`)

func workKeyOf(candidate Candidate) workKey {
	id := candidate.URL
	if arxiv := ArXivPageID(id); arxiv != "" {
		id = arxivDOI(arxiv)
	}
	if DOIFrom(id) == id {
		id = strings.ToLower(id)
		if strings.HasPrefix(id, strings.ToLower(arxivDOI(""))) {
			id = arxivVersion.ReplaceAllString(id, "")
		}
	}
	first, _, _ := strings.Cut(candidate.Authors, ",")
	family := ""
	if names := strings.Fields(strings.TrimSuffix(first, " et al.")); len(names) > 0 {
		family = names[len(names)-1]
	}
	return workKey{
		id:     id,
		title:  lettersAndDigits(candidate.Title),
		author: lettersAndDigits(family),
		year:   candidate.Year,
		book:   !ofWorkKind(candidate, kindPaper),
	}
}

func lettersAndDigits(text string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			return unicode.ToLower(char)
		}
		return -1
	}, text)
}
