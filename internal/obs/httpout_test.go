package obs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type tripperFunc func(*http.Request) (*http.Response, error)

func (f tripperFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// TestOutboundRequestLevels: a remote's answer, refusal or timeout is never an
// operator's fault — an answered request is DEBUG, an error status or a
// transport failure INFO, a failure the caller renders as its answer DEBUG.
func TestOutboundRequestLevels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		presence bool
		answer   func(*http.Request) (*http.Response, error)
		want     string
	}{
		{"answered", false, status(http.StatusOK), "DEBUG"},
		{"redirect", false, status(http.StatusFound), "DEBUG"},
		{"bad request", false, status(http.StatusBadRequest), "INFO"},
		{"refused", false, status(http.StatusTooManyRequests), "INFO"},
		{"transport failure", false, failure, "INFO"},
		{"probed transport failure", true, failure, "DEBUG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, recorder := Test(t)
			if tc.presence {
				ctx = Presence(ctx)
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://remote.example.test/page", nil)
			if response, err := RoundTripper(tripperFunc(tc.answer)).RoundTrip(request); err == nil {
				response.Body.Close()
			}
			records := recorder.Records()
			if len(records) != 1 || records[0].Message != "http.out.request" || records[0].Level != tc.want {
				t.Fatalf("records = %+v, want one http.out.request at %s", records, tc.want)
			}
		})
	}
}

func status(code int) func(*http.Request) (*http.Response, error) {
	return func(request *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		recorder.WriteHeader(code)
		response := recorder.Result()
		response.Request = request
		return response, nil
	}
}

func failure(*http.Request) (*http.Response, error) {
	return nil, errors.New("read tcp: connection reset by peer")
}

// TestProcessLevel: a process door records a failure its caller planned for —
// a cancel, a deadline, an error marked Expected — at INFO, any other at ERROR.
func TestProcessLevel(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, "INFO"},
		{context.Canceled, "INFO"},
		{context.DeadlineExceeded, "INFO"},
		{Expected(errors.New("conversion exceeded its deadline")), "INFO"},
		{errors.New("exec: no such file"), "ERROR"},
	} {
		if got := processLevel(tc.err).String(); got != tc.want {
			t.Fatalf("processLevel(%v) = %s, want %s", tc.err, got, tc.want)
		}
	}
}
