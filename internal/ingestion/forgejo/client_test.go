package forgejo_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
	forgejoclient "github.com/alrayyes/pipeline-analytics/internal/ingestion/forgejo"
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

	t.Run("sends an authenticated request creating a push webhook", func(t *testing.T) {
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
			_, _ = w.Write([]byte(`{"id": 7}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
			CallbackURL: "https://example.com/webhooks/forgejo",
			Secret:      "shh",
		})
		require.NoError(t, err)

		require.Equal(t, http.MethodPost, gotMethod)
		require.Equal(t, "/api/v1/repos/alrayyes/dotfiles/hooks", gotPath)
		require.Equal(t, "token forgejo_test_token", gotAuth)
		require.Contains(t, gotBody, `"events":["push"]`)
		require.Contains(t, gotBody, "https://example.com/webhooks/forgejo")
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			InstanceURL: "https://example.com",
			Identifier:  "not-owner-slash-name",
			Token:       "t",
		})
		require.ErrorIs(t, err, forgejoclient.ErrInvalidIdentifier)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "insufficient scope"}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		err = client.CreateWebhook(context.Background(), ingestion.CreateWebhookRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "t",
		})
		require.Error(t, err)
	})
}

const actionRunsPayload = `{
  "total_count": 1,
  "workflow_runs": [
    {
      "id": 42,
      "path": ".gitea/workflows/ci.yml",
      "status": "completed",
      "conclusion": "success",
      "started_at": "2026-09-15T10:00:00Z",
      "completed_at": "2026-09-15T10:05:00Z",
      "html_url": "https://forgejo.example.com/alrayyes/dotfiles/actions/runs/42",
      "head_branch": "main",
      "head_sha": "c4d291a",
      "display_title": "fix(stripe): webhook retry",
      "actor": {"login": "marcus-v"}
    }
  ]
}`

const actionJobsPayloadWrapped = `{
  "total_count": 1,
  "jobs": [
    {
      "id": 100,
      "run_id": 42,
      "name": "build",
      "status": "completed",
      "conclusion": "success",
      "created_at": "2026-09-15T09:59:00Z",
      "started_at": "2026-09-15T10:00:00Z",
      "completed_at": "2026-09-15T10:04:00Z",
      "html_url": "https://forgejo.example.com/alrayyes/dotfiles/actions/runs/42/jobs/100",
      "steps": [
        {"name": "checkout", "status": "completed", "conclusion": "success", "number": 1}
      ]
    }
  ]
}`

// actionJobsPayloadBareArray is the shape confirmed against a real
// deployment (github.com/alrayyes/pipeline-analytics#123): the jobs
// endpoint can return a bare array instead of the {"jobs": [...]} wrapper
// the Gitea SDK's own ActionWorkflowJobsResponse type expects -- unlike
// #121, this hits repos with genuine CI history, so it can't be shrugged
// off as "no pipelines."
const actionJobsPayloadBareArray = `[
  {
    "id": 100,
    "run_id": 42,
    "name": "build",
    "status": "completed",
    "conclusion": "success",
    "created_at": "2026-09-15T09:59:00Z",
    "started_at": "2026-09-15T10:00:00Z",
    "completed_at": "2026-09-15T10:04:00Z",
    "html_url": "https://forgejo.example.com/alrayyes/dotfiles/actions/runs/42/jobs/100",
    "steps": [
      {"name": "checkout", "status": "completed", "conclusion": "success", "number": 1}
    ]
  }
]`

func TestClient_ListRecentRuns(t *testing.T) {
	t.Parallel()

	assertParsedJobs := func(t *testing.T, result ingestion.ListRunsResult) {
		t.Helper()

		require.False(t, result.NotModified)
		require.Empty(t, result.ETag) // Forgejo has no conditional-request support here
		require.Len(t, result.Runs, 1)

		run := result.Runs[0]
		require.Equal(t, "42", run.ForgeRunID)
		require.Equal(t, "ci", run.PipelineName)
		require.Equal(t, "success", run.Conclusion)
		require.Equal(t, "main", run.Branch)
		require.Equal(t, "c4d291a", run.SHA)
		require.Equal(t, "fix(stripe): webhook retry", run.Message)
		require.Equal(t, "marcus-v", run.Actor)
		require.Len(t, run.Jobs, 1)

		job := run.Jobs[0]
		require.Equal(t, "100", job.ForgeJobID)
		require.Equal(t, "build", job.Name)
		require.Len(t, job.Steps, 1)
		require.Equal(t, "checkout", job.Steps[0].Name)
	}

	t.Run("fetches recent runs with their jobs and steps -- jobs wrapped in {jobs: [...]}", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			switch r.URL.Path {
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionRunsPayload))
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs/42/jobs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionJobsPayloadWrapped))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		assertParsedJobs(t, result)
	})

	t.Run("fetches recent runs with their jobs and steps -- jobs as a bare array (#123)", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			switch r.URL.Path {
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionRunsPayload))
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs/42/jobs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionJobsPayloadBareArray))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		assertParsedJobs(t, result)
	})

	t.Run("treats a 404 on the jobs endpoint as no job detail, not an error -- not every Forgejo version implements it", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionRunsPayload))
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs/42/jobs":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("404 page not found"))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		require.Len(t, result.Runs, 1)
		require.Empty(t, result.Runs[0].Jobs)
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{InstanceURL: "https://example.com", Identifier: "not-owner-slash-name"})
		require.ErrorIs(t, err, forgejoclient.ErrInvalidIdentifier)
	})

	t.Run("treats a 404 on the runs endpoint as no runs, not an error -- Forgejo 404s a repo with no Actions configured", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "The target couldn't be found."}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/thinkpad-nixos",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		require.Empty(t, result.Runs)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "insufficient scope"}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{InstanceURL: server.URL, Identifier: "alrayyes/dotfiles", Token: "t"})
		require.Error(t, err)
	})

	t.Run("KnownRuns is ignored -- jobs are still fetched unconditionally", func(t *testing.T) {
		t.Parallel()

		jobsFetched := false

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")

			switch r.URL.Path {
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionRunsPayload))
			case "/api/v1/repos/alrayyes/dotfiles/actions/runs/42/jobs":
				jobsFetched = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(actionJobsPayloadWrapped))
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
			}
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		result, err := client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
			KnownRuns: map[string]ingestion.RunState{
				"42": {Status: "completed", Conclusion: "success"},
			},
		})
		require.NoError(t, err)
		require.True(t, jobsFetched)
		require.Len(t, result.Runs[0].Jobs, 1)
	})
}

// TestClient_FetchWorkflowJobsDoesNotUseGlobalDefaultHTTPClient guards
// against the bug in #305: fetchWorkflowJobs (listWorkflowJobs' transport)
// used to call http.DefaultClient.Do directly, sharing one connection
// pool with every other package's tests. httptest.Server.Close calls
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
func TestClient_FetchWorkflowJobsDoesNotUseGlobalDefaultHTTPClient(t *testing.T) {
	originalDefaultClient := http.DefaultClient
	http.DefaultClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errDefaultClientUsed
		}),
	}
	t.Cleanup(func() { http.DefaultClient = originalDefaultClient })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/api/v1/repos/alrayyes/dotfiles/actions/runs":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(actionRunsPayload))
		case "/api/v1/repos/alrayyes/dotfiles/actions/runs/42/jobs":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(actionJobsPayloadWrapped))
		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := forgejoclient.NewClient()
	require.NoError(t, err)

	_, err = client.ListRecentRuns(context.Background(), ingestion.ListRunsRequest{
		InstanceURL: server.URL,
		Identifier:  "alrayyes/dotfiles",
		Token:       "forgejo_test_token",
	})
	require.NoError(t, err)
}

func TestClient_ListAccessibleRepos(t *testing.T) {
	t.Parallel()

	t.Run("sends an authenticated request and returns full_name identifiers", func(t *testing.T) {
		t.Parallel()

		var gotPath, gotAuth string

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"full_name": "alrayyes/dotfiles"}, {"full_name": "alrayyes/pipeline-analytics"}]`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{
			InstanceURL: server.URL,
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)

		require.Equal(t, "/api/v1/user/repos", gotPath)
		require.Equal(t, "token forgejo_test_token", gotAuth)
		require.Equal(t, []string{"alrayyes/dotfiles", "alrayyes/pipeline-analytics"}, repos)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		_, err = client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{
			InstanceURL: server.URL,
			Token:       "bad",
		})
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

			// Rewrite (not append to) the query -- the Gitea SDK always
			// sends an explicit page= param, so appending would shadow it
			// with a duplicate instead of overriding it. Headers also have
			// to be set before WriteHeader -- once that's called, the
			// response is flushed and a later Header().Set is silently
			// ignored.
			nextURL := *r.URL
			q := nextURL.Query()
			q.Set("page", "2")
			nextURL.RawQuery = q.Encode()
			w.Header().Set("Link", `<`+nextURL.String()+`>; rel="next"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"full_name": "alrayyes/page-one-repo"}]`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{
			InstanceURL: server.URL,
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)

		require.Equal(t, []string{"alrayyes/page-one-repo", "alrayyes/page-two-repo"}, repos)
	})

	t.Run("excludes archived, forked, and mirror repos", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[
				{"full_name": "alrayyes/normal-repo", "archived": false, "fork": false, "mirror": false},
				{"full_name": "alrayyes/archived-repo", "archived": true, "fork": false, "mirror": false},
				{"full_name": "alrayyes/forked-repo", "archived": false, "fork": true, "mirror": false},
				{"full_name": "alrayyes/mirrored-repo", "archived": false, "fork": false, "mirror": true}
			]`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		repos, err := client.ListAccessibleRepos(context.Background(), ingestion.ListAccessibleReposRequest{
			InstanceURL: server.URL,
			Token:       "forgejo_test_token",
		})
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
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/dotfiles", "archived": false, "fork": false, "mirror": false}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/dotfiles",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)

		require.Equal(t, "/api/v1/repos/alrayyes/dotfiles", gotPath)
		require.Equal(t, "token forgejo_test_token", gotAuth)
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

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/old-repo",
			Token:       "forgejo_test_token",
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

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/a-fork",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		require.True(t, meta.Fork)
	})

	t.Run("reports a mirror", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"full_name": "alrayyes/a-mirror", "mirror": true}`))
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		meta, err := client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/a-mirror",
			Token:       "forgejo_test_token",
		})
		require.NoError(t, err)
		require.True(t, meta.Mirror)
	})

	t.Run("rejects an identifier not in owner/name form", func(t *testing.T) {
		t.Parallel()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		_, err = client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: "https://example.com",
			Identifier:  "not-owner-slash-name",
			Token:       "forgejo_test_token",
		})
		require.ErrorIs(t, err, forgejoclient.ErrInvalidIdentifier)
	})

	t.Run("wraps a forge-side failure", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		_, err = client.GetRepo(context.Background(), ingestion.GetRepoRequest{
			InstanceURL: server.URL,
			Identifier:  "alrayyes/gone",
			Token:       "forgejo_test_token",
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

		client, err := forgejoclient.NewClient()
		require.NoError(t, err)

		return client.CheckRunAccess(context.Background(), ingestion.GetRepoRequest{InstanceURL: server.URL, Identifier: "o/n", Token: "tok"})
	}

	t.Run("asks for one run with the token", func(t *testing.T) {
		t.Parallel()

		var seen http.Request

		require.NoError(t, check(t, http.StatusOK, &seen))
		require.Equal(t, "/api/v1/repos/o/n/actions/runs", seen.URL.Path)
		require.Equal(t, "1", seen.URL.Query().Get("limit"))
		require.Equal(t, "token tok", seen.Header.Get("Authorization"))
	})

	t.Run("a token without Actions access is refused", func(t *testing.T) {
		t.Parallel()

		require.Error(t, check(t, http.StatusForbidden, nil))
	})

	t.Run("a repo with no runs route is not a refusal", func(t *testing.T) {
		t.Parallel()

		require.NoError(t, check(t, http.StatusNotFound, nil))
	})
}
