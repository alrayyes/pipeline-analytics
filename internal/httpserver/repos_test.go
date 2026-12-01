package httpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	authsqlite "github.com/alrayyes/pipeline-analytics/internal/auth/sqlite"
	"github.com/alrayyes/pipeline-analytics/internal/db"
	"github.com/alrayyes/pipeline-analytics/internal/httpserver"
	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
	ingestionsqlite "github.com/alrayyes/pipeline-analytics/internal/ingestion/sqlite"
	"github.com/alrayyes/pipeline-analytics/internal/metrics"
	metricssqlite "github.com/alrayyes/pipeline-analytics/internal/metrics/sqlite"
	"github.com/stretchr/testify/require"
)

type fakeForgeClient struct {
	err             error
	discoveredRepos []string
	discoverErr     error
	rateLimits      map[string]ingestion.RateLimitSnapshot
	// getRepoMeta/getRepoErr are separate from err -- a test exercising a
	// CreateWebhook failure (via err) shouldn't also fail the GetRepo
	// check Register now runs first.
	getRepoMeta ingestion.RepoMetadata
	getRepoErr  error
	// runAccessErr is what CheckRunAccess answers.
	runAccessErr error
}

func (f *fakeForgeClient) RateLimitFor(token string) (ingestion.RateLimitSnapshot, bool) {
	snapshot, ok := f.rateLimits[token]

	return snapshot, ok
}

func (f *fakeForgeClient) CreateWebhook(context.Context, ingestion.CreateWebhookRequest) error {
	return f.err
}

func (f *fakeForgeClient) ListRecentRuns(context.Context, ingestion.ListRunsRequest) (ingestion.ListRunsResult, error) {
	return ingestion.ListRunsResult{}, nil
}

func (f *fakeForgeClient) CheckRunAccess(context.Context, ingestion.GetRepoRequest) error {
	return f.runAccessErr
}

func (f *fakeForgeClient) GetRepo(context.Context, ingestion.GetRepoRequest) (ingestion.RepoMetadata, error) {
	return f.getRepoMeta, f.getRepoErr
}

func (f *fakeForgeClient) ListAccessibleRepos(context.Context, ingestion.ListAccessibleReposRequest) ([]string, error) {
	return f.discoveredRepos, f.discoverErr
}

var testAssets fs.FS = fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}

// repoListResponse mirrors the handler's wrapped GET /api/repos response
// shape, kept loose (map per repo) since these tests only assert on a
// handful of fields.
type repoListResponse struct {
	Repos   []map[string]any `json:"repos"`
	HasMore bool             `json:"hasMore"`
}

// testServer is an httpserver.New() instance plus a ready-made session
// cookie for tests that need to call a gated endpoint.
type testServer struct {
	http.Handler
	sessionCookie *http.Cookie
	runStore      ingestion.RunStore
}

// authenticated clones req with the test server's session cookie attached.
func (s testServer) authenticated(req *http.Request) *http.Request {
	req.AddCookie(s.sessionCookie)

	return req
}

func newTestServer(t *testing.T, forgeErr error) testServer {
	t.Helper()

	return newTestServerWithAssets(t, forgeErr, testAssets)
}

func newTestServerWithAssets(t *testing.T, forgeErr error, assets fs.FS) testServer {
	t.Helper()

	return newTestServerWithStore(t, forgeErr, assets, nil)
}

var errDatabaseLocked = errors.New("database is locked")

// failingGetStore is a store whose repo lookup fails the way a database does,
// with an error that isn't ingestion.ErrRepoNotFound.
type failingGetStore struct {
	ingestion.Store
}

func (failingGetStore) GetRepo(context.Context, string) (ingestion.Repo, error) {
	return ingestion.Repo{}, errDatabaseLocked
}

// failingDeleteStore is a store whose repo removal fails the way a database
// does, with an error that isn't ingestion.ErrRepoNotFound.
type failingDeleteStore struct {
	ingestion.Store
}

func (failingDeleteStore) DeleteRepo(context.Context, string) error {
	return errDatabaseLocked
}

// newTestServerWithStore is newTestServerWithAssets, but the handlers read
// through wrap(store) when wrap is set -- for exercising a store failure.
func newTestServerWithStore(t *testing.T, forgeErr error, assets fs.FS, wrap func(ingestion.Store) ingestion.Store) testServer {
	t.Helper()

	conn, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, db.Migrate(context.Background(), conn))

	ingestionStore := ingestionsqlite.NewStore(conn, make([]byte, 32))
	registrar := ingestion.NewRegistrar(ingestionStore, map[ingestion.Forge]ingestion.ForgeClient{
		ingestion.ForgeGitHub:  &fakeForgeClient{err: forgeErr},
		ingestion.ForgeForgejo: &fakeForgeClient{err: forgeErr},
	}, "https://example.com")

	authStore := authsqlite.NewStore(conn)
	ctx := context.Background()
	user, err := authStore.CreateUser(ctx, []byte("test-handle"), "admin")
	require.NoError(t, err)
	sessionID, err := authStore.CreateSession(ctx, user.ID)
	require.NoError(t, err)

	var readStore ingestion.Store = ingestionStore
	if wrap != nil {
		readStore = wrap(ingestionStore)
	}

	handler := httpserver.New(httpserver.Deps{
		Registrar:      registrar,
		IngestionStore: readStore,
		RunStore:       ingestionStore,
		Metrics:        metrics.NewService(metricssqlite.NewStore(conn)),
		AuthStore:      authStore,
		Version:        "test-version",
		Assets:         assets,
	})

	cookie := &http.Cookie{
		Name:     "session",
		Value:    sessionID,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}

	return testServer{Handler: handler, sessionCookie: cookie, runStore: ingestionStore}
}

// newTestServerWithRepoMeta is newTestServer, but the fake forge clients
// report meta from GetRepo -- for exercising Register's archived/fork/
// mirror rejection.
func newTestServerWithRepoMeta(t *testing.T, meta ingestion.RepoMetadata) testServer {
	t.Helper()

	conn, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, db.Migrate(context.Background(), conn))

	ingestionStore := ingestionsqlite.NewStore(conn, make([]byte, 32))
	registrar := ingestion.NewRegistrar(ingestionStore, map[ingestion.Forge]ingestion.ForgeClient{
		ingestion.ForgeGitHub:  &fakeForgeClient{getRepoMeta: meta},
		ingestion.ForgeForgejo: &fakeForgeClient{getRepoMeta: meta},
	}, "https://example.com")

	authStore := authsqlite.NewStore(conn)
	ctx := context.Background()
	user, err := authStore.CreateUser(ctx, []byte("test-handle"), "admin")
	require.NoError(t, err)
	sessionID, err := authStore.CreateSession(ctx, user.ID)
	require.NoError(t, err)

	handler := httpserver.New(httpserver.Deps{
		Registrar:      registrar,
		IngestionStore: ingestionStore,
		RunStore:       ingestionStore,
		Metrics:        metrics.NewService(metricssqlite.NewStore(conn)),
		AuthStore:      authStore,
		Version:        "test-version",
		Assets:         testAssets,
	})

	cookie := &http.Cookie{
		Name:     "session",
		Value:    sessionID,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}

	return testServer{Handler: handler, sessionCookie: cookie, runStore: ingestionStore}
}

func newTestServerWithDiscovery(t *testing.T, discoveredRepos []string, discoverErr error) testServer {
	t.Helper()

	conn, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, db.Migrate(context.Background(), conn))

	ingestionStore := ingestionsqlite.NewStore(conn, make([]byte, 32))
	client := &fakeForgeClient{discoveredRepos: discoveredRepos, discoverErr: discoverErr}
	registrar := ingestion.NewRegistrar(ingestionStore, map[ingestion.Forge]ingestion.ForgeClient{
		ingestion.ForgeGitHub:  client,
		ingestion.ForgeForgejo: client,
	}, "https://example.com")

	authStore := authsqlite.NewStore(conn)
	ctx := context.Background()
	user, err := authStore.CreateUser(ctx, []byte("test-handle"), "admin")
	require.NoError(t, err)
	sessionID, err := authStore.CreateSession(ctx, user.ID)
	require.NoError(t, err)

	handler := httpserver.New(httpserver.Deps{
		Registrar:      registrar,
		IngestionStore: ingestionStore,
		RunStore:       ingestionStore,
		Metrics:        metrics.NewService(metricssqlite.NewStore(conn)),
		AuthStore:      authStore,
		Version:        "test-version",
		Assets:         testAssets,
	})

	cookie := &http.Cookie{
		Name:     "session",
		Value:    sessionID,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}

	return testServer{Handler: handler, sessionCookie: cookie, runStore: ingestionStore}
}

func TestReposDiscover(t *testing.T) {
	t.Parallel()

	t.Run("returns the repos the token can access", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithDiscovery(t, []string{"alrayyes/pipeline-analytics", "alrayyes/dotfiles"}, nil)

		body, err := json.Marshal(map[string]string{
			"forge": "github",
			"token": "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos/discover", bytes.NewReader(body)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)

		var got []string
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, []string{"alrayyes/pipeline-analytics", "alrayyes/dotfiles"}, got)
	})

	t.Run("surfaces a forge error as 502", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithDiscovery(t, nil, errPermissionDenied)

		body, err := json.Marshal(map[string]string{ //nolint:gosec // test fixture value, not a real credential
			"forge": "github",
			"token": "ghp_badtoken",
		})
		require.NoError(t, err)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos/discover", bytes.NewReader(body)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadGateway, rec.Code)
	})

	t.Run("rejects a request missing the token", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithDiscovery(t, nil, nil)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos/discover", bytes.NewReader([]byte(`{"forge":"github"}`))))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("rejects an unauthenticated request", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithDiscovery(t, nil, nil)

		req := httptest.NewRequest(http.MethodPost, "/api/repos/discover", bytes.NewReader([]byte(`{}`)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

func TestReposRegisterAndList(t *testing.T) {
	t.Parallel()

	t.Run("registers a repo and returns it masked, active on webhook success", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusCreated, rec.Code)

		var got map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, "active", got["ingestionStatus"])
		require.Equal(t, "****1234", got["tokenMasked"])
		require.NotContains(t, rec.Body.String(), "supersecrettoken")
	})

	t.Run("webhook failure registers the repo as degraded, not an error response", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, errPermissionDenied)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusCreated, rec.Code)

		var got map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, "degraded", got["ingestionStatus"])
		require.Contains(t, got["ingestionStatusReason"], "permission denied")
	})

	t.Run("rejects a request missing required fields", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader([]byte(`{"forge":"github"}`))))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("rejects an unauthenticated request", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/repos", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("list returns every registered repo", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		postReq := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		srv.ServeHTTP(httptest.NewRecorder(), postReq)

		getReq := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, getReq)

		require.Equal(t, http.StatusOK, rec.Code)

		var got repoListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.False(t, got.HasMore)
		require.Len(t, got.Repos, 1)
	})

	t.Run("list filters by the forge query param", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		register := func(forge, identifier string) {
			t.Helper()

			body, err := json.Marshal(map[string]string{
				"forge":      forge,
				"identifier": identifier,
				"token":      "ghp_supersecrettoken1234",
			})
			require.NoError(t, err)

			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			srv.ServeHTTP(httptest.NewRecorder(), req)
		}
		register("github", "alrayyes/pipeline-analytics")
		register("forgejo", "alrayyes/dotfiles")

		getReq := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos?forge=github", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, getReq)

		require.Equal(t, http.StatusOK, rec.Code)

		var got repoListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got.Repos, 1)
		require.Equal(t, "github", got.Repos[0]["forge"])
	})

	t.Run("list paginates with limit and offset", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		register := func(identifier string) {
			t.Helper()

			body, err := json.Marshal(map[string]string{
				"forge":      "github",
				"identifier": identifier,
				"token":      "ghp_supersecrettoken1234",
			})
			require.NoError(t, err)

			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			srv.ServeHTTP(httptest.NewRecorder(), req)
		}
		register("alrayyes/repo-0")
		register("alrayyes/repo-1")
		register("alrayyes/repo-2")

		firstPage := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos?limit=2&offset=0", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, firstPage)

		require.Equal(t, http.StatusOK, rec.Code)

		var got repoListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.True(t, got.HasMore)
		require.Len(t, got.Repos, 2)

		secondPage := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos?limit=2&offset=2", nil))
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, secondPage)

		require.Equal(t, http.StatusOK, rec.Code)

		got = repoListResponse{}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.False(t, got.HasMore)
		require.Len(t, got.Repos, 1)
	})
}

func TestReposRegister_AlreadyTracked(t *testing.T) {
	t.Parallel()

	t.Run("re-registering the same forge and identifier returns 409, not 500", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		first := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		firstRec := httptest.NewRecorder()
		srv.ServeHTTP(firstRec, first)
		require.Equal(t, http.StatusCreated, firstRec.Code)

		second := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		secondRec := httptest.NewRecorder()
		srv.ServeHTTP(secondRec, second)

		require.Equal(t, http.StatusConflict, secondRec.Code)

		var got map[string]any
		require.NoError(t, json.Unmarshal(secondRec.Body.Bytes(), &got))
		require.Equal(t, "already_tracked", got["code"])
	})

	t.Run("a duplicate registration does not create a second row", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		for range 2 {
			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
		}

		listReq := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos", nil))
		listRec := httptest.NewRecorder()
		srv.ServeHTTP(listRec, listReq)

		var got repoListResponse
		require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &got))
		require.Len(t, got.Repos, 1)
	})
}

func TestReposRegister_ArchivedForkMirror(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		meta         ingestion.RepoMetadata
		wantCode     string
		wantContains string
	}{
		{
			name:         "an archived repo",
			meta:         ingestion.RepoMetadata{Archived: true},
			wantCode:     "repo_archived",
			wantContains: "archived",
		},
		{
			name:         "a fork",
			meta:         ingestion.RepoMetadata{Fork: true},
			wantCode:     "repo_fork",
			wantContains: "fork",
		},
		{
			name:         "a mirror",
			meta:         ingestion.RepoMetadata{Mirror: true},
			wantCode:     "repo_mirror",
			wantContains: "mirror",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+" is rejected with 409 and a distinct reason", func(t *testing.T) {
			t.Parallel()

			srv := newTestServerWithRepoMeta(t, tc.meta)

			body, err := json.Marshal(map[string]string{
				"forge":      "github",
				"identifier": "alrayyes/some-repo",
				"token":      "ghp_supersecrettoken1234",
			})
			require.NoError(t, err)

			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)

			require.Equal(t, http.StatusConflict, rec.Code)

			var got map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			require.Equal(t, tc.wantCode, got["code"])
			require.Contains(t, got["message"], tc.wantContains)

			listReq := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos", nil))
			listRec := httptest.NewRecorder()
			srv.ServeHTTP(listRec, listReq)

			var list repoListResponse
			require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &list))
			require.Empty(t, list.Repos)
		})
	}

	t.Run("a normal repo still registers", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithRepoMeta(t, ingestion.RepoMetadata{})

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusCreated, rec.Code)
	})
}

// TestReposRegister_LogsFailures swaps the package-global slog default to
// capture output, so it (and its subtests) deliberately don't call
// t.Parallel() -- concurrent tests logging through the same swapped default
// would race on it. Go only starts running parallel-marked tests once every
// non-parallel top-level test in the package has finished, so this being
// sequential is what keeps the swap race-free without every other test in
// the package needing to avoid parallelism too.
func TestReposRegister_LogsFailures(t *testing.T) {
	captureLogs := func(t *testing.T) *bytes.Buffer {
		t.Helper()

		var buf bytes.Buffer

		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(previous) })

		return &buf
	}

	t.Run("a duplicate registration is logged", func(t *testing.T) {
		logs := captureLogs(t)
		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		for range 2 {
			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
		}

		require.Contains(t, logs.String(), "alrayyes/pipeline-analytics")
	})

	t.Run("any other registration failure is also logged", func(t *testing.T) {
		logs := captureLogs(t)

		conn, err := db.Open(":memory:")
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, conn.Close()) })
		require.NoError(t, db.Migrate(context.Background(), conn))

		// A key of the wrong length makes CreateRepo's token encryption
		// fail before it ever reaches the UNIQUE constraint -- a real,
		// non-duplicate failure exercising the handler's other error path.
		badStore := ingestionsqlite.NewStore(conn, []byte("too-short"))
		registrar := ingestion.NewRegistrar(badStore, map[ingestion.Forge]ingestion.ForgeClient{
			ingestion.ForgeGitHub: &fakeForgeClient{},
		}, "https://example.com")

		authStore := authsqlite.NewStore(conn)
		ctx := context.Background()
		user, err := authStore.CreateUser(ctx, []byte("test-handle"), "admin")
		require.NoError(t, err)
		sessionID, err := authStore.CreateSession(ctx, user.ID)
		require.NoError(t, err)

		handler := httpserver.New(httpserver.Deps{
			Registrar:      registrar,
			IngestionStore: badStore,
			RunStore:       badStore,
			Metrics:        metrics.NewService(metricssqlite.NewStore(conn)),
			AuthStore:      authStore,
			Version:        "test-version",
			Assets:         testAssets,
		})

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body))
		req.AddCookie(&http.Cookie{
			Name:     "session",
			Value:    sessionID,
			HttpOnly: true,
			Secure:   true,
			SameSite: http.SameSiteStrictMode,
		})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Contains(t, logs.String(), "alrayyes/pipeline-analytics")
	})
}

func TestReposIdentifiers(t *testing.T) {
	t.Parallel()

	t.Run("returns every tracked identifier for the forge, unpaginated", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		for i := range 25 {
			body, err := json.Marshal(map[string]string{
				"forge":      "github",
				"identifier": fmt.Sprintf("alrayyes/repo-%d", i),
				"token":      "ghp_supersecrettoken1234",
			})
			require.NoError(t, err)

			req := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			require.Equal(t, http.StatusCreated, rec.Code)
		}

		req := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos/identifiers?forge=github", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)

		var got struct {
			Identifiers []string `json:"identifiers"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Len(t, got.Identifiers, 25)
		require.Contains(t, got.Identifiers, "alrayyes/repo-24")
	})

	t.Run("rejects a missing forge", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos/identifiers", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("rejects an unauthenticated request", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/repos/identifiers?forge=github", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

func TestReposGet(t *testing.T) {
	t.Parallel()

	get := func(srv testServer, id string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos/"+id, nil)))

		return rec
	}

	t.Run("returns the repo with its token masked as the list does", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)
		id := seedRepoWithToken(t, srv, "alrayyes/pipeline-analytics", "ghp_supersecrettoken1234")

		rec := get(srv, id)

		require.Equal(t, http.StatusOK, rec.Code)

		var got map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		require.Equal(t, id, got["id"])
		require.Equal(t, "alrayyes/pipeline-analytics", got["identifier"])
		require.Equal(t, "****1234", got["tokenMasked"])
	})

	t.Run("never carries the token itself", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)
		id := seedRepoWithToken(t, srv, "alrayyes/pipeline-analytics", "ghp_supersecrettoken1234")

		require.NotContains(t, get(srv, id).Body.String(), "supersecrettoken")
	})

	t.Run("an unknown id is a 404 with the API's error body", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		rec := get(srv, "does-not-exist")

		require.Equal(t, http.StatusNotFound, rec.Code)
		require.JSONEq(t, `{"code":"not_found","message":"repo not found"}`, rec.Body.String())
	})

	t.Run("a store failure is a 500, not a 404", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithStore(t, nil, testAssets, func(s ingestion.Store) ingestion.Store {
			return failingGetStore{Store: s}
		})

		rec := get(srv, "any-id")

		require.Equal(t, http.StatusInternalServerError, rec.Code)
	})

	t.Run("a store failure carries the internal_error body and no detail", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithStore(t, nil, testAssets, func(s ingestion.Store) ingestion.Store {
			return failingGetStore{Store: s}
		})

		rec := get(srv, "any-id")

		require.JSONEq(t, `{"code":"internal_error","message":"get repo"}`, rec.Body.String())
	})

	t.Run("rejects an unauthenticated request", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/repos/some-id", nil))

		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

func TestReposUntrack(t *testing.T) {
	t.Parallel()

	t.Run("untracking a repo removes it from the list", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		body, err := json.Marshal(map[string]string{
			"forge":      "github",
			"identifier": "alrayyes/pipeline-analytics",
			"token":      "ghp_supersecrettoken1234",
		})
		require.NoError(t, err)

		postReq := srv.authenticated(httptest.NewRequest(http.MethodPost, "/api/repos", bytes.NewReader(body)))
		postRec := httptest.NewRecorder()
		srv.ServeHTTP(postRec, postReq)

		var created map[string]any
		require.NoError(t, json.Unmarshal(postRec.Body.Bytes(), &created))
		id, ok := created["id"].(string)
		require.True(t, ok)

		delReq := srv.authenticated(httptest.NewRequest(http.MethodDelete, "/api/repos/"+id, nil))
		delRec := httptest.NewRecorder()
		srv.ServeHTTP(delRec, delReq)

		require.Equal(t, http.StatusNoContent, delRec.Code)

		getReq := srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos", nil))
		getRec := httptest.NewRecorder()
		srv.ServeHTTP(getRec, getReq)

		var got repoListResponse
		require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &got))
		require.Empty(t, got.Repos)
	})

	t.Run("untracking an unknown repo returns 404", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := srv.authenticated(httptest.NewRequest(http.MethodDelete, "/api/repos/does-not-exist", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("a store failure is a 500 with no detail, not a 404", func(t *testing.T) {
		t.Parallel()

		srv := newTestServerWithStore(t, nil, testAssets, func(s ingestion.Store) ingestion.Store {
			return failingDeleteStore{Store: s}
		})

		req := srv.authenticated(httptest.NewRequest(http.MethodDelete, "/api/repos/any-id", nil))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.JSONEq(t, `{"code":"internal_error","message":"untrack repo"}`, rec.Body.String())
	})

	t.Run("rejects an unauthenticated request", func(t *testing.T) {
		t.Parallel()

		srv := newTestServer(t, nil)

		req := httptest.NewRequest(http.MethodDelete, "/api/repos/some-id", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

var errPermissionDenied = permissionDeniedError{}

type permissionDeniedError struct{}

func (permissionDeniedError) Error() string { return "permission denied" }

// Not parallel, for the reason TestReposRegister_LogsFailures gives.
func TestReposGet_LogsStoreFailures(t *testing.T) {
	var buf bytes.Buffer

	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	srv := newTestServerWithStore(t, nil, testAssets, func(s ingestion.Store) ingestion.Store {
		return failingGetStore{Store: s}
	})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, srv.authenticated(httptest.NewRequest(http.MethodGet, "/api/repos/any-id", nil)))

	require.Contains(t, buf.String(), "database is locked")
}
