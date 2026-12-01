package ingestion

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// TokenReplacement is what happened to one tracked repo when its token was
// replaced. Reason says why the repo kept its old token, with the new one
// redacted, and is empty when Replaced is true.
type TokenReplacement struct {
	RepoID     string
	Identifier string
	Replaced   bool
	Reason     string
}

// tokenCheckTimeout bounds the questions asked of the forge about one repo, so
// one that hangs doesn't hang the whole replacement.
const tokenCheckTimeout = 15 * time.Second

// NormalizeInstanceURL returns the form a Forgejo instance URL is compared
// in: surrounding spaces and a trailing slash don't make it another instance.
func NormalizeInstanceURL(instanceURL string) string {
	return strings.TrimRight(strings.TrimSpace(instanceURL), "/")
}

// ReplaceToken gives every repo tracked on the forge (and, for Forgejo, the
// instance) a new token, ordered by identifier. A repo is only changed once
// the forge has shown both it and its workflow runs to that token, so one it
// refuses never overwrites one that may still work. Write access can't be
// checked without changing something. The webhook, its secret and the stored
// history are left alone. A repo untracked meanwhile is left out of the result.
func (r *Registrar) ReplaceToken(ctx context.Context, forge Forge, instanceURL, token string) ([]TokenReplacement, error) {
	client, ok := r.clients[forge]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoForgeClient, forge)
	}

	repos, _, err := r.store.ListRepos(ctx, RepoListFilter{Forge: forge})
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}

	slices.SortFunc(repos, func(a, b Repo) int { return cmp.Compare(a.Identifier, b.Identifier) })

	results := []TokenReplacement{}

	for _, repo := range repos {
		if repo.Forge != forge || (forge == ForgeForgejo &&
			NormalizeInstanceURL(repo.ForgejoInstanceURL) != NormalizeInstanceURL(instanceURL)) {
			continue
		}

		result := TokenReplacement{RepoID: repo.ID, Identifier: repo.Identifier}

		err := checkToken(ctx, client, GetRepoRequest{
			InstanceURL: repo.ForgejoInstanceURL,
			Identifier:  repo.Identifier,
			Token:       token,
		})
		if err != nil {
			result.Reason = redactToken(err, token).Error()
			slog.WarnContext(ctx, "repo kept its old token",
				slog.String("repo", repo.Identifier), slog.String("reason", result.Reason))
		} else {
			err := r.store.SetRepoToken(ctx, repo.ID, token)
			if errors.Is(err, ErrRepoNotFound) {
				continue
			}

			if err != nil {
				return nil, fmt.Errorf("replace token of %s: %w", repo.Identifier, err)
			}

			result.Replaced = true
		}

		results = append(results, result)
	}

	return results, nil
}

// checkToken asks the forge whether the token can do for the repo what
// reconciliation will ask of it.
func checkToken(ctx context.Context, client ForgeClient, req GetRepoRequest) error {
	ctx, cancel := context.WithTimeout(ctx, tokenCheckTimeout)
	defer cancel()

	if _, err := client.GetRepo(ctx, req); err != nil {
		return fmt.Errorf("check repo access: %w", err)
	}

	if err := client.CheckRunAccess(ctx, req); err != nil {
		return fmt.Errorf("check workflow run access: %w", err)
	}

	return nil
}
