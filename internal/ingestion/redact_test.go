package ingestion_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
	"github.com/stretchr/testify/require"
)

const leakedToken = "0123456789abcdef0123456789abcdef01234567"

var errRejected = errors.New("token rejected")

// echoedTokenError is what Forgejo answers a rejected token with: an error
// that repeats it.
func echoedTokenError(token string) error {
	return fmt.Errorf("access token does not exist [sha: %s]: %w", token, errRejected)
}

func requireRedacted(t *testing.T, text string) {
	t.Helper()

	require.NotContains(t, text, leakedToken)
	require.Contains(t, text, "access token does not exist [sha: [redacted]]")
}

func TestForgeErrorsNeverCarryTheToken(t *testing.T) {
	t.Parallel()

	forges := func(client ingestion.ForgeClient) map[ingestion.Forge]ingestion.ForgeClient {
		return map[ingestion.Forge]ingestion.ForgeClient{ingestion.ForgeGitHub: client}
	}

	t.Run("reconciliation", func(t *testing.T) {
		t.Parallel()

		store := &tokenStore{fakeStore: newFakeStore()}
		repo, err := store.CreateRepo(context.Background(), ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/n"})
		require.NoError(t, err)

		client := &fakeForgeClient{listRunsFunc: func(context.Context, ingestion.ListRunsRequest) (ingestion.ListRunsResult, error) {
			return ingestion.ListRunsResult{}, echoedTokenError(leakedToken)
		}}

		err = ingestion.NewReconciler(store, newFakeRunStore(), forges(client)).ReconcileRepo(context.Background(), repo)

		require.ErrorIs(t, err, errRejected)
		requireRedacted(t, err.Error())
	})

	t.Run("the reason a registration degraded", func(t *testing.T) {
		t.Parallel()

		store := newFakeStore()
		client := &fakeForgeClient{err: echoedTokenError(leakedToken)}

		repo, err := ingestion.NewRegistrar(store, forges(client), "https://example.com").Register(context.Background(),
			ingestion.NewRepo{Forge: ingestion.ForgeGitHub, Identifier: "o/n", Token: leakedToken})
		require.NoError(t, err)

		requireRedacted(t, repo.IngestionStatusReason)

		stored, err := store.GetRepo(context.Background(), repo.ID)
		require.NoError(t, err)
		requireRedacted(t, stored.IngestionStatusReason)
	})

	t.Run("discovery", func(t *testing.T) {
		t.Parallel()

		client := &fakeForgeClient{err: echoedTokenError(leakedToken)}

		_, err := ingestion.NewRegistrar(newFakeStore(), forges(client), "https://example.com").
			Discover(context.Background(), ingestion.ForgeGitHub, "", leakedToken)

		require.ErrorIs(t, err, errRejected)
		requireRedacted(t, err.Error())
	})

	t.Run("a job log", func(t *testing.T) {
		t.Parallel()

		// fakeLogRepos hands out the token "secret".
		reader := &fakeReader{err: echoedTokenError("secret")}

		_, err := newLogService(reader, ingestion.ForgeGitHub).Tail(context.Background(), "run", "job", 50)

		require.ErrorIs(t, err, errRejected)
		require.NotContains(t, err.Error(), "secret")
	})

	t.Run("a run action", func(t *testing.T) {
		t.Parallel()

		actor := &fakeActor{err: echoedTokenError("secret")}
		service := newActionService(ingestion.Run{RepoID: "r1", ForgeRunID: "9", Status: "completed"}, nil, githubRepos(), actor)

		err := service.Rerun(context.Background(), "run")

		require.ErrorIs(t, err, errRejected)
		require.NotContains(t, err.Error(), "secret")
	})

	// A token saved with stray whitespace still authenticates, because it's
	// trimmed on the wire, so the forge echoes it without.
	for name, saved := range map[string]string{
		"a trailing space": leakedToken + " ",
		"a leading tab":    "\t" + leakedToken,
		"a newline":        leakedToken + "\r\n",
	} {
		t.Run("a token saved with "+name, func(t *testing.T) {
			t.Parallel()

			client := &fakeForgeClient{err: echoedTokenError(leakedToken)}

			_, err := ingestion.NewRegistrar(newFakeStore(), forges(client), "https://example.com").
				Discover(context.Background(), ingestion.ForgeGitHub, "", saved)

			require.ErrorIs(t, err, errRejected)
			requireRedacted(t, err.Error())
		})
	}

	t.Run("a token that is only whitespace", func(t *testing.T) {
		t.Parallel()

		client := &fakeForgeClient{err: errRejected}

		_, err := ingestion.NewRegistrar(newFakeStore(), forges(client), "https://example.com").
			Discover(context.Background(), ingestion.ForgeGitHub, "", " ")

		require.EqualError(t, err, "discover repos: token rejected")
	})

	t.Run("an error with no token to hide is left alone", func(t *testing.T) {
		t.Parallel()

		client := &fakeForgeClient{err: errRejected}

		_, err := ingestion.NewRegistrar(newFakeStore(), forges(client), "https://example.com").
			Discover(context.Background(), ingestion.ForgeGitHub, "", "")

		require.EqualError(t, err, "discover repos: token rejected")
	})
}

// tokenStore is a fakeStore whose repos have a token.
type tokenStore struct{ *fakeStore }

func (s *tokenStore) RepoToken(context.Context, string) (string, error) {
	return leakedToken, nil
}
