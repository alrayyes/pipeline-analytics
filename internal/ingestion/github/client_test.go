package github_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
	ghclient "github.com/alrayyes/pipeline-analytics/internal/ingestion/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errDefaultClientUsed is returned by a roundTripFunc standing in for
// http.DefaultClient's transport, so a test can prove a Client never
// reaches it.
var errDefaultClientUsed = errors.New("http.DefaultClient must not be used")

// roundTripFunc adapts a plain function to http.RoundTripper, so a test
// can stand in for the transport without a fake server.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestClient_CreateWebhook(t *testing.T) {
	t.Parallel()

	t.Run("sends an authenticated request creating a workflow webhook", func(t *testing.T) {
		t.Parallel()

		var gotMethod, gotPath, gotAuth, gotBody string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")

			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			gotBody = string(body)

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id": 42}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			Identifier:  "alrayyes/pipeline-analytics",
			Token:       "ghp_test",
			CallbackURL: "https://example.com/webhooks/github",
			Secret:      "shh",
		})
		require.NoError(t, err)

		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/repos/alrayyes/pipeline-analytics/hooks", gotPath)
		require.Equal(t, "Bearer ghp_test", gotAuth)
		require.Contains(t, gotBody, "workflow_job")
		require.Contains(t, gotBody, "https://example.com/webhooks/github")
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := ghclient.NewClient("")
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			Identifier: "not-owner-slash-name",
			Token:      "ghp_test",
		})
		require.ErrorIs(t, err, ghclient.ErrInvalidIdentifier)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "insufficient scope"}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
		})
		require.Error(t, err)
	})
}

const workflowRunsPayload = `{
  "workflow_runs": [
    {
      "id": 1001,
      "name": "CI",
      "status": "completed",
      "conclusion": "success",
      "run_started_at": "2026-09-15T10:00:00Z",
      "updated_at": "2026-09-15T10:05:00Z",
      "html_url": "https://github.com/alrayyes/pipeline-analytics/actions/runs/1001",
      "head_branch": "main",
      "head_sha": "a8f9c1e3b2d4f6a8c0e2a4b6d8f0a2c4e6b8d0f2",
      "head_commit": {"message": "fix(stripe): webhook retry\n\nBody."},
      "actor": {"login": "marcus-v"}
    }
  ]
}`

const workflowJobsPayload = `{
  "jobs": [
    {
      "id": 5001,
      "name": "build",
      "status": "completed",
      "conclusion": "success",
      "created_at": "2026-09-15T09:59:00Z",
      "started_at": "2026-09-15T10:00:00Z",
      "completed_at": "2026-09-15T10:04:00Z",
      "html_url": "https://github.com/alrayyes/pipeline-analytics/actions/runs/1001/job/5001",
      "steps": [
        {"name": "checkout", "status": "completed", "conclusion": "success", "number": 1}
      ]
    }
  ]
}`

func TestClient_ListRecentRuns(t *testing.T) {
	t.Parallel()

	t.Run("a first poll (no ETag) fetches runs with their jobs and steps", func(t *testing.T) {
		t.Parallel()

		var gotIfNoneMatch string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/alrayyes/pipeline-analytics/actions/runs":
				gotIfNoneMatch = r.Header.Get("If-None-Match")
				w.Header().Set("ETag", `"v2"`)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowRunsPayload))
			case "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowJobsPayload))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
		})
		require.NoError(t, err)

		require.Empty(t, gotIfNoneMatch)
		require.False(t, result.NotModified)
		require.Equal(t, `"v2"`, result.ETag)
		require.Len(t, result.Runs, 1)

		run := result.Runs[0]
		require.Equal(t, "1001", run.ForgeRunID)
		require.Equal(t, "CI", run.PipelineName)
		require.Equal(t, "success", run.Conclusion)
		require.Equal(t, "main", run.Branch)
		require.Equal(t, "a8f9c1e3b2d4f6a8c0e2a4b6d8f0a2c4e6b8d0f2", run.SHA)
		require.Equal(t, "fix(stripe): webhook retry", run.Message)
		require.Equal(t, "marcus-v", run.Actor)
		require.Len(t, run.Jobs, 1)

		job := run.Jobs[0]
		require.Equal(t, "5001", job.ForgeJobID)
		require.Equal(t, "build", job.Name)
		require.Len(t, job.Steps, 1)
		require.Equal(t, "checkout", job.Steps[0].Name)
	})

	t.Run("sends the repo's ETag as If-None-Match and reports 304 as unmodified", func(t *testing.T) {
		t.Parallel()

		var gotIfNoneMatch string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs" {
				t.Fatal("jobs should never be fetched for an unmodified run list")
			}

			gotIfNoneMatch = r.Header.Get("If-None-Match")
			w.WriteHeader(http.StatusNotModified)
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
			ETag:       `"v1"`,
		})
		require.NoError(t, err)

		require.Equal(t, `"v1"`, gotIfNoneMatch)
		require.True(t, result.NotModified)
		require.Empty(t, result.Runs)
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := ghclient.NewClient("")
		require.NoError(t, err)

		_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{Identifier: "not-owner-slash-name"})
		require.ErrorIs(t, err, ghclient.ErrInvalidIdentifier)
	})

	t.Run("wraps an unexpected status from the forge", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{Identifier: "alrayyes/pipeline-analytics", Token: "ghp_test"})
		require.Error(t, err)
	})
}

// TestClient_ConditionalGetDoesNotUseGlobalDefaultHTTPClient guards
// against the bug in #305: conditionalGet (ListRecentRuns' transport) used
// to call http.DefaultClient.Do directly, sharing one connection pool
// with every other package's tests. httptest.Server.Close calls
// http.DefaultTransport.CloseIdleConnections as a courtesy to callers of
// the default client, so a parallel test's server shutting down could
// break an unrelated in-flight request through the *same* global
// transport -- intermittently, since it depends on timing.
//
// Not run with t.Parallel(): it swaps the package-level http.DefaultClient
// for the duration of the test, which would race any test sharing it. Go
// runs every non-parallel top-level test to completion, restoring
// DefaultClient included, before any t.Parallel() test in this binary
// starts, so this is safe alongside the parallel tests above.
func TestClient_ConditionalGetDoesNotUseGlobalDefaultHTTPClient(t *testing.T) {
	originalDefaultClient := http.DefaultClient
	http.DefaultClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errDefaultClientUsed
		}),
	}
	t.Cleanup(func() { http.DefaultClient = originalDefaultClient })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/alrayyes/pipeline-analytics/actions/runs":
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"workflow_runs": []}`))
		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := ghclient.NewClient(server.URL + "/")
	require.NoError(t, err)

	_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
		Identifier: "alrayyes/pipeline-analytics",
		Token:      "ghp_test",
	})
	require.NoError(t, err)
}

// TestClient_ListRecentRuns_KnownRuns covers the per-run skip-refetch
// behavior separately from TestClient_ListRecentRuns' other scenarios --
// kept apart so neither function grows past a reasonable size/complexity
// for one test.
func TestClient_ListRecentRuns_KnownRuns(t *testing.T) {
	t.Parallel()

	t.Run("skips fetching jobs for a run matching KnownRuns", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs" {
				t.Fatal("jobs should not be fetched for a run whose status/conclusion already matches KnownRuns")
			}

			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(workflowRunsPayload))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
			KnownRuns: map[string]ingestion.RunState{
				"1001": {Status: "completed", Conclusion: "success"},
			},
		})
		require.NoError(t, err)
		require.Len(t, result.Runs, 1)
		require.Empty(t, result.Runs[0].Jobs)
	})

	t.Run("still fetches jobs for a run whose conclusion differs from KnownRuns", func(t *testing.T) {
		t.Parallel()

		jobsFetched := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/alrayyes/pipeline-analytics/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowRunsPayload))
			case "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs":
				jobsFetched = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowJobsPayload))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		// KnownRuns says this run last completed as a failure; the fresh
		// listing reports success -- the conclusion changed, so jobs must
		// still be fetched even though the status (completed) didn't.
		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
			KnownRuns: map[string]ingestion.RunState{
				"1001": {Status: "completed", Conclusion: "failure"},
			},
		})
		require.NoError(t, err)
		require.True(t, jobsFetched)
		require.Len(t, result.Runs[0].Jobs, 1)
	})

	t.Run("still fetches jobs for a run transitioning into completed", func(t *testing.T) {
		t.Parallel()

		jobsFetched := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/alrayyes/pipeline-analytics/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowRunsPayload))
			case "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs":
				jobsFetched = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowJobsPayload))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		// KnownRuns says this run was still in progress as of the last
		// poll; workflowRunsPayload (this poll) reports it completed --
		// jobs must be fetched for a run finishing, not just for one
		// whose conclusion changed after already being completed.
		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
			KnownRuns: map[string]ingestion.RunState{
				"1001": {Status: "in_progress"},
			},
		})
		require.NoError(t, err)
		require.True(t, jobsFetched)
		require.Len(t, result.Runs[0].Jobs, 1)
	})

	t.Run("still fetches jobs for a run re-run under the same id (completed -> in_progress)", func(t *testing.T) {
		t.Parallel()

		jobsFetched := false
		rerunPayload := `{
  "workflow_runs": [
    {
      "id": 1001,
      "name": "CI",
      "status": "in_progress",
      "conclusion": "",
      "run_started_at": "2026-09-16T10:00:00Z",
      "updated_at": "2026-09-16T10:00:00Z",
      "html_url": "https://github.com/alrayyes/pipeline-analytics/actions/runs/1001"
    }
  ]
}`

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/alrayyes/pipeline-analytics/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(rerunPayload))
			case "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs":
				jobsFetched = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowJobsPayload))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		// KnownRuns says this run already completed; the fresh listing
		// reports it back as in_progress under the same run ID -- a
		// re-run. The skip is not a one-time flag: jobs must be fetched
		// again here even though this exact run was skipped on an
		// earlier poll.
		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
			KnownRuns: map[string]ingestion.RunState{
				"1001": {Status: "completed", Conclusion: "success"},
			},
		})
		require.NoError(t, err)
		require.True(t, jobsFetched)
		require.Len(t, result.Runs[0].Jobs, 1)
	})
}

func TestClient_RateLimitFor(t *testing.T) {
	t.Parallel()

	t.Run("captures the rate-limit headers from a real response, per token", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4987")
			w.Header().Set("X-RateLimit-Used", "13")
			w.Header().Set("X-RateLimit-Reset", "1700000000")
			w.Header().Set("X-RateLimit-Resource", "core")

			switch r.URL.Path {
			case "/repos/alrayyes/pipeline-analytics/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowRunsPayload))
			case "/repos/alrayyes/pipeline-analytics/actions/runs/1001/jobs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(workflowJobsPayload))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		_, ok := client.RateLimitFor("ghp_test")
		require.False(t, ok, "no request made with this token yet")

		_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
		})
		require.NoError(t, err)

		snapshot, ok := client.RateLimitFor("ghp_test")
		require.True(t, ok)
		require.Equal(t, 5000, snapshot.Limit)
		require.Equal(t, 4987, snapshot.Remaining)
		require.Equal(t, 13, snapshot.Used)
		require.Equal(t, "core", snapshot.Resource)
		require.Equal(t, time.Unix(1700000000, 0), snapshot.ResetAt)
	})
}

func TestClient_ListAccessibleRepos(t *testing.T) {
	t.Parallel()

	t.Run("sends an authenticated request and returns full_name identifiers", func(t *testing.T) {
		t.Parallel()

		var gotPath, gotAuth, gotQuery string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotQuery = r.URL.RawQuery

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"full_name": "alrayyes/pipeline-analytics"}, {"full_name": "alrayyes/dotfiles"}]`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{
			Token: "ghp_test",
		})
		require.NoError(t, err)

		require.Equal(t, "/user/repos", gotPath)
		require.Equal(t, "Bearer ghp_test", gotAuth)
		require.Contains(t, gotQuery, "sort=pushed")
		require.Equal(t, []string{"alrayyes/pipeline-analytics", "alrayyes/dotfiles"}, repos)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		_, err = client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{Token: "bad"})
		require.Error(t, err)
	})

	t.Run("follows pagination across multiple pages", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			if r.URL.Query().Get("page") == "2" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"full_name": "alrayyes/page-two-repo"}]`))

				return
			}

			// Rewrite (not append to) the query so this doesn't produce a
			// second, shadowed "page" param if the request already carried
			// one. Headers also have to be set before WriteHeader -- once
			// that's called, the response is flushed and a later
			// Header().Set is silently ignored.
			nextURL := *r.URL
			q := nextURL.Query()
			q.Set("page", "2")
			nextURL.RawQuery = q.Encode()
			w.Header().Set("Link", `<`+nextURL.String()+`>; rel="next"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"full_name": "alrayyes/page-one-repo"}]`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{Token: "ghp_test"})
		require.NoError(t, err)

		require.Equal(t, []string{"alrayyes/page-one-repo", "alrayyes/page-two-repo"}, repos)
	})

	t.Run("excludes archived, forked, and mirror repos", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[
				{"full_name": "alrayyes/normal-repo", "archived": false, "fork": false},
				{"full_name": "alrayyes/archived-repo", "archived": true, "fork": false},
				{"full_name": "alrayyes/forked-repo", "archived": false, "fork": true},
				{"full_name": "alrayyes/mirrored-repo", "archived": false, "fork": false, "mirror_url": "https://svn.example.com/repo"}
			]`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{Token: "ghp_test"})
		require.NoError(t, err)

		require.Equal(t, []string{"alrayyes/normal-repo"}, repos)
	})
}

func TestClient_GetRepo(t *testing.T) {
	t.Parallel()

	t.Run("returns a normal repo's status", func(t *testing.T) {
		t.Parallel()

		var gotPath, gotAuth string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/pipeline-analytics", "archived": false, "fork": false}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "alrayyes/pipeline-analytics",
			Token:      "ghp_test",
		})
		require.NoError(t, err)

		require.Equal(t, "/repos/alrayyes/pipeline-analytics", gotPath)
		require.Equal(t, "Bearer ghp_test", gotAuth)
		require.Equal(t, ingestion.RepoMetadata{}, meta)
	})

	t.Run("reports an archived repo", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/old-repo", "archived": true}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "alrayyes/old-repo",
			Token:      "ghp_test",
		})
		require.NoError(t, err)
		require.True(t, meta.Archived)
	})

	t.Run("reports a fork", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/a-fork", "fork": true}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "alrayyes/a-fork",
			Token:      "ghp_test",
		})
		require.NoError(t, err)
		require.True(t, meta.Fork)
	})

	t.Run("reports a mirror", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/a-mirror", "mirror_url": "https://svn.example.com/repo"}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "alrayyes/a-mirror",
			Token:      "ghp_test",
		})
		require.NoError(t, err)
		require.True(t, meta.Mirror)
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := ghclient.NewClient("")
		require.NoError(t, err)

		_, err = client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "not-owner-slash-name",
			Token:      "ghp_test",
		})
		require.ErrorIs(t, err, ghclient.ErrInvalidIdentifier)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		_, err = client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			Identifier: "alrayyes/gone",
			Token:      "ghp_test",
		})
		require.Error(t, err)
	})
}

func TestClient_CheckRunAccess(t *testing.T) {
	t.Parallel()

	check := func(t *testing.T, status int, seen *http.Request) error {
		t.Helper()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if seen != nil {
				*seen = *r.Clone(context.Background())
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"total_count": 0, "workflow_runs": []}`))
		}))
		defer server.Close()

		client, err := ghclient.NewClient(server.URL + "/")
		require.NoError(t, err)

		return client.CheckRunAccess(context.Background(), ingestion.GetRepoRequest{Identifier: "o/n", Token: "tok"})
	}

	t.Run("asks for one run with the token", func(t *testing.T) {
		t.Parallel()

		var seen http.Request

		require.NoError(t, check(t, http.StatusOK, &seen))
		require.Equal(t, "/repos/o/n/actions/runs", seen.URL.Path)
		require.Equal(t, "1", seen.URL.Query().Get("per_page"))
		require.Equal(t, "Bearer tok", seen.Header.Get("Authorization"))
	})

	t.Run("a token without Actions access is refused", func(t *testing.T) {
		t.Parallel()

		require.Error(t, check(t, http.StatusForbidden, nil))
	})

	t.Run("a runs route that isn't found is a refusal", func(t *testing.T) {
		t.Parallel()

		require.Error(t, check(t, http.StatusNotFound, nil))
	})
}
