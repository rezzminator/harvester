package harvest

import (
	"net/http"
)

// originMissing reports that the origin itself answered the page does not
// exist (404) or is gone (410). A Wayback copy is not the page the caller
// asked for, so it may not stand in for it: the ladder fails naming the origin's status. A wall is not an
// answer about the page, so a challenge keeps every rung open; so does a DOI
// source, whose scholarly pivot resolves the work elsewhere.
func originMissing(status int, challenge bool, source string) bool {
	return !challenge && (status == http.StatusNotFound || status == http.StatusGone) && DOIFrom(source) == ""
}

// deliveredStatus is the HTTP status of what delivered the stored page, the
// result's http_status: the fetched page's own, but where an extractor that
// readsSiteAPI rendered it from its site's API while the origin answered an
// error or a wall, the API's: 200, since every record it kept was answered
// below 400 (loaders.go keeps no answer of status 400 or above).
func (page convertedPage) deliveredStatus(status int) int {
	if page.siteAPI && status >= http.StatusBadRequest {
		return http.StatusOK
	}
	return status
}
