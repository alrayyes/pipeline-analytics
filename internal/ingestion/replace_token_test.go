package ingestion_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
	"github.com/stretchr/testify/require"
)

var (
	errBadCredentials = errors.New("401 bad credentials")
	errDiskFull       = errors.New("disk full")
)

// pickyForge rejects the tokens of the repos named in rejects, the way a
// forge does for one the token can't read, and records any webhook call.
type pickyForge struct {
	fakeForgeClient

	rejects map[string]bool
	// noActions names the repos the token can see but whose runs it can't read.
	noActions map[string]bool
	unbounded int
	webhooks  int
}

func (f *pickyForge) CheckRunAccess(_ context.Context, req ingestion.GetRepoRequest) error {
	if f.noActions[req.Identifier] {
		return fmt.Errorf("%w: no Actions access for %s", errBadCredentials, req.Token)
	}

	return nil
}

func (f *pickyForge) GetRepo(ctx context.Context, req ingestion.GetRepoRequest) (ingestion.RepoMetadata, error) {
	if _, ok := ctx.Deadline(); !ok {
		f.unbounded++
	}

	if f.rejects[req.Identifier] {
		return ingestion.RepoMetadata{}, fmt.Errorf("%w for token %s", errBadCredentials, req.Token)
	}

	return ingestion.RepoMetadata{}, nil
}

func (f *pickyForge) CreateWebhook(context.Context, ingestion.CreateWebhookRequest) error {
	f.webhooks++

	return nil
}

func forges(client ingestion.ForgeClient) map[ingestion.Forge]ingestion.ForgeClient {
	return map[ingestion.Forge]ingestion.ForgeClient{ingestion.ForgeGitHub: client, ingestion.ForgeForgejo: client}
}

func trackRepos(t *testing.T, store *fakeStore, repos ...ingestion.NewRepo) []ingestion.Repo {
	t.Helper()

	tracked := make([]ingestion.Repo, 0, len(repos))

	for _, in := range repos {
		repo, err := store.CreateRepo(context.Background(), in)
		require.NoError(t, err)

		tracked = append(tracked, repo)
	}

	return tracked
}

func TestRegistrar_ReplaceToken(t *testing.T) {
	t.Parallel()

	const token = "ghp_replacement9999"

	t.Run("gives every repo on the forge the new token and leaves the webhook alone", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/b", Token: "old_bbbb"},
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
			ingestion.NewRepo{Forge: ingestion.ForgeForgejo, ForgejoInstanceURL: "https://git.example", Identifier: "o/c", Token: "old_cccc"},
		)
		client := &pickyForge{}

		got, err := ingestion.NewRegistrar(store, forges(client), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.NoError(t, err)
		require.Equal(t, []ingestion.TokenReplacement{
			{RepoID: repos[1].ID, Identifier: "o/a", Replaced: true},
			{RepoID: repos[0].ID, Identifier: "o/b", Replaced: true},
		}, got)
		require.Equal(t, map[string]string{repos[0].ID: token, repos[1].ID: token}, store.replaced)
		require.Zero(t, client.webhooks)
		require.Zero(t, client.unbounded, "a forge that hangs must not hang the request")
	})

	t.Run("keeps the old token of a repo whose runs the new one can't read", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
		)
		client := &pickyForge{noActions: map[string]bool{"o/a": true}}

		got, err := ingestion.NewRegistrar(store, forges(client), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.NoError(t, err)
		require.Equal(t, []ingestion.TokenReplacement{
			{RepoID: repos[0].ID, Identifier: "o/a", Reason: "check workflow run access: 401 bad credentials: no Actions access for [redacted]"},
		}, got)
		require.Empty(t, store.replaced)
	})

	t.Run("leaves out a repo untracked while it was being checked", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/b", Token: "old_bbbb"},
		)
		store.setTokenErr = map[string]error{repos[0].ID: ingestion.ErrRepoNotFound}

		got, err := ingestion.NewRegistrar(store, forges(&pickyForge{}), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.NoError(t, err)
		require.Equal(t, []ingestion.TokenReplacement{{RepoID: repos[1].ID, Identifier: "o/b", Replaced: true}}, got)
	})

	t.Run("a storage failure is an error", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
		)
		store.setTokenErr = map[string]error{repos[0].ID: errDiskFull}

		_, err := ingestion.NewRegistrar(store, forges(&pickyForge{}), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.ErrorIs(t, err, errDiskFull)
	})

	t.Run("the next reconcile uses the new token", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
		)

		var polled string

		client := &pickyForge{
			listRunsFunc: func(_ context.Context, req ingestion.ListRunsRequest) (ingestion.ListRunsResult, error) {
				polled = req.Token

				return ingestion.ListRunsResult{}, nil
			},
		}

		_, err := ingestion.NewRegistrar(store, forges(client), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.NoError(t, err)
		require.NoError(t, ingestion.NewReconciler(store, newFakeRunStore(), forges(client)).
			ReconcileRepo(context.Background(), repos[0]))
		require.Equal(t, token, polled)
	})

	t.Run("keeps the old token of a repo the forge rejects the new one for, and says why", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/a", Token: "old_aaaa"},
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/b", Token: "old_bbbb"},
		)

		got, err := ingestion.NewRegistrar(store, forges(&pickyForge{rejects: map[string]bool{"o/a": true}}), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.NoError(t, err)
		require.Equal(t, []ingestion.TokenReplacement{
			{RepoID: repos[0].ID, Identifier: "o/a", Reason: "check repo access: 401 bad credentials for token [redacted]"},
			{RepoID: repos[1].ID, Identifier: "o/b", Replaced: true},
		}, got)
		require.Equal(t, map[string]string{repos[1].ID: token}, store.replaced)
	})

	t.Run("matches a Forgejo instance whatever its trailing slash", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		repos := trackRepos(t, store,
			ingestion.NewRepo{Forge: ingestion.ForgeForgejo, ForgejoInstanceURL: "https://git.example/", Identifier: "o/a", Token: "old_aaaa"},
			ingestion.NewRepo{Forge: ingestion.ForgeForgejo, ForgejoInstanceURL: "https://other.example", Identifier: "o/b", Token: "old_bbbb"},
		)

		got, err := ingestion.NewRegistrar(store, forges(&pickyForge{}), "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeForgejo, "https://git.example", token)
		require.NoError(t, err)
		require.Len(t, got, 1)
		require.Equal(t, repos[0].ID, got[0].RepoID)
	})

	t.Run("a forge with no client is an error", func(t *testing.T) {
		t.Parallel()

		_, err := ingestion.NewRegistrar(newFakeStore(), nil, "https://example.com").
			ReplaceToken(context.Background(), ingestion.ForgeGitHub, "", token)
		require.ErrorIs(t, err, ingestion.ErrNoForgeClient)
	})
}
