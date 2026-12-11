package business

import (
	"errors"
	"net/http"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// The repository read a pull request starts with: a repository GitHub refuses
// (deleted or renamed: 404; a revoked token: 401 or 403) is the asker's to
// act on, a helpers.Refused (400), and never "try again"; GitHub failing, or
// asking us to wait, is (ERRCODES-2, CODE-REVIEWER-905 item 3).
func TestARepositoryGitHubRefusesIsTheAskersAndOneItFailsIsToTryAgain(t *testing.T) {
	was := githubHTTPClient
	t.Cleanup(func() { githubHTTPClient = was })
	for _, c := range []struct {
		name    string
		status  int
		limited bool
		refused bool
	}{
		{"a repository deleted or renamed", http.StatusNotFound, false, true},
		{"a revoked token", http.StatusUnauthorized, false, true},
		{"a token without access", http.StatusForbidden, false, true},
		{"GitHub asking us to wait", http.StatusForbidden, true, false},
		{"GitHub failing", http.StatusBadGateway, false, false},
	} {
		githubHTTPClient = mockClient(c.status, `{"message":"x"}`, nil)
		if c.limited {
			githubHTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := mockClient(c.status, `{}`, nil).Transport.RoundTrip(r)
				resp.Header.Set("X-RateLimit-Remaining", "0")
				return resp, err
			})}
		}
		_, err := getGitHubDefaultBranch("acme", "web", "token")
		if err == nil || errors.Is(err, helpers.ErrRefused) != c.refused {
			t.Errorf("%s (%d): %v, refused %v, want refused %v", c.name, c.status, err, errors.Is(err, helpers.ErrRefused), c.refused)
		}
	}
	githubHTTPClient = mockClient(http.StatusOK, `{"default_branch":"trunk"}`, nil)
	if got, err := getGitHubDefaultBranch("acme", "web", "token"); err != nil || got != "trunk" {
		t.Errorf("a repository GitHub reads: %q %v, want trunk", got, err)
	}
}
