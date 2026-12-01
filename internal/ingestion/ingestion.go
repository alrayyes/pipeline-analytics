// Package ingestion holds the forge-ingestion domain: tracked repos and the
// port their storage is reached through. See
// openspec/changes/add-pipeline-dashboard/specs/forge-ingestion/spec.md.
package ingestion

import (
	"context"
	"errors"
	"time"
)

// ErrRepoAlreadyTracked is returned by CreateRepo when a repo with the same
// forge, identifier, and (for Forgejo) instance URL is already tracked.
var ErrRepoAlreadyTracked = errors.New("repo already tracked")

// ErrRepoNotFound is returned by a Store when no repo matches the requested
// id. Any other error from a lookup is a store failure, not a missing repo.
var ErrRepoNotFound = errors.New("repo not found")

// Returned by Register when the repo being registered is archived, a fork,
// or a mirror -- checked authoritatively via GetRepo, not trusted from a
// prior Discover result.
var (
	ErrRepoArchived = errors.New("repo is archived")
	ErrRepoFork     = errors.New("repo is a fork")
	ErrRepoMirror   = errors.New("repo is a mirror")
)

// Forge identifies which forge a tracked repo lives on.
type Forge string

// The forges pipeline-analytics tracks repos on.
const (
	ForgeGitHub  Forge = "github"
	ForgeForgejo Forge = "forgejo"
)

// Status is a tracked repo's ingestion health.
type Status string

// The ingestion statuses a tracked repo can be in.
const (
	StatusPending  Status = "pending"
	StatusActive   Status = "active"
	StatusDegraded Status = "degraded"
)

// Repo is a tracked repository. Its raw or encrypted token is never part of
// this type -- TokenMasked is all a caller outside the store ever sees.
type Repo struct {
	ID                    string
	Forge                 Forge
	Identifier            string
	ForgejoInstanceURL    string
	TokenMasked           string
	WebhookSecret         string
	IngestionStatus       Status
	IngestionStatusReason string
	// ReconcileETag is the response ETag from the repo's last reconciliation
	// poll (GitHub only), used as If-None-Match on the next poll so an
	// unchanged repo costs no rate-limit budget. Empty before the first poll.
	ReconcileETag string
	CreatedAt     time.Time
}

// NewRepo is the input to registering a repo for tracking.
type NewRepo struct {
	Forge              Forge
	Identifier         string
	ForgejoInstanceURL string
	Token              string
}

// RepoListFilter narrows ListRepos to one forge and/or one page, ordered
// oldest-created first. The zero value matches every tracked repo,
// unfiltered and unpaginated -- what reconciliation and the rate-limit
// insights page need, since they operate over every repo rather than one
// page a user is looking at.
type RepoListFilter struct {
	// Forge restricts the list to one forge. Empty matches every forge.
	Forge Forge
	// Limit caps how many repos are returned. Zero means unlimited.
	Limit int
	// Offset skips this many matching repos before the page starts.
	Offset int
}

// Store is the port the domain persists tracked repos through.
type Store interface {
	CreateRepo(ctx context.Context, repo NewRepo) (Repo, error)
	// ListRepos returns the repos matching filter, plus whether more repos
	// beyond this page also match -- always false when filter.Limit is 0.
	ListRepos(ctx context.Context, filter RepoListFilter) (repos []Repo, hasMore bool, err error)
	// ListRepoIdentifiers returns every tracked identifier for forge (and,
	// for Forgejo, instanceURL), unpaginated -- for a "is this already
	// tracked" check that has to see every tracked repo, not just the page
	// a paginated list happens to be showing.
	ListRepoIdentifiers(ctx context.Context, forge Forge, instanceURL string) ([]string, error)
	// GetRepo returns the repo with the id, or ErrRepoNotFound when none
	// matches.
	GetRepo(ctx context.Context, id string) (Repo, error)
	// DeleteRepo stops tracking a repo. The schema's ON DELETE CASCADE
	// removes its stored runs, jobs, and steps along with it -- it does
	// not attempt to delete the webhook created on the forge, since no
	// webhook ID is stored at registration time to delete it by.
	DeleteRepo(ctx context.Context, id string) error
	// RepoToken returns the decrypted token for internal use (calling the
	// forge's API) -- never exposed over HTTP.
	RepoToken(ctx context.Context, id string) (string, error)
	// SetRepoToken replaces a repo's token, and nothing else about it, or
	// returns ErrRepoNotFound.
	SetRepoToken(ctx context.Context, id, token string) error
	// SetIngestionStatus records whether webhook registration (or later
	// ingestion) succeeded, and why when it didn't.
	SetIngestionStatus(ctx context.Context, id string, status Status, reason string) error
	// SetReconcileETag records the ETag from a repo's most recent
	// reconciliation poll, for use as If-None-Match on the next one.
	SetReconcileETag(ctx context.Context, id string, etag string) error
}

// RepoReconciler is the port webhook ingestion calls to trigger an
// immediate reconciliation poll for one repo, for a forge whose webhook
// delivery carries no usable run data of its own -- Forgejo, see
// ProcessForgejoEvent.
type RepoReconciler interface {
	ReconcileRepo(ctx context.Context, repo Repo) error
}

// CreateWebhookRequest is what a ForgeClient needs to register a webhook on
// a tracked repo.
type CreateWebhookRequest struct {
	// InstanceURL is set for Forgejo, empty for GitHub.
	InstanceURL string
	Identifier  string
	Token       string
	CallbackURL string
	Secret      string
}

// ForgeClient is the port the domain calls out to a forge's REST API
// through, to manage the webhook a tracked repo needs and to reconcile
// tracked repos' recent run history.
type ForgeClient interface {
	CreateWebhook(ctx context.Context, req CreateWebhookRequest) error
	// ListRecentRuns lists a tracked repo's recent workflow runs (with their
	// jobs and steps) for reconciliation polling. On GitHub, req.ETag is
	// sent as If-None-Match; ListRunsResult.NotModified is true when the
	// forge reports nothing changed, costing no rate-limit budget.
	ListRecentRuns(ctx context.Context, req ListRunsRequest) (ListRunsResult, error)
	// ListAccessibleRepos lists "owner/name" identifiers the given token can
	// access, for the registration UI's repo picker. Called with a token
	// that hasn't been stored yet -- never persisted or logged.
	ListAccessibleRepos(ctx context.Context, req ListAccessibleReposRequest) ([]string, error)
	// GetRepo looks up one repo's current archived/fork/mirror status
	// directly, for an authoritative check at registration time rather
	// than trusting a possibly-stale ListAccessibleRepos result.
	GetRepo(ctx context.Context, req GetRepoRequest) (RepoMetadata, error)
	// CheckRunAccess reports whether the token can read the repo's workflow
	// runs, which reconciliation needs and GetRepo doesn't prove.
	CheckRunAccess(ctx context.Context, req GetRepoRequest) error
}

// GetRepoRequest is what GetRepo needs to look up one repo.
type GetRepoRequest struct {
	// InstanceURL is set for Forgejo, empty for GitHub.
	InstanceURL string
	Identifier  string
	Token       string
}

// RepoMetadata is a repo's archived/fork/mirror status, from a single-repo
// lookup at registration time -- see ErrRepoArchived/ErrRepoFork/
// ErrRepoMirror.
type RepoMetadata struct {
	Archived bool
	Fork     bool
	Mirror   bool
}

// RateLimitSnapshot is a forge API's most recently observed rate-limit
// status for one token.
type RateLimitSnapshot struct {
	Limit     int
	Remaining int
	Used      int
	Resource  string
	ResetAt   time.Time
}

// RateLimitReporter is implemented by a ForgeClient that can report the
// rate-limit status it last observed a token being given, read from a real
// response's headers rather than a dedicated poll -- GitHub only; Forgejo
// has no equivalent concept and its ForgeClient doesn't implement this.
type RateLimitReporter interface {
	// RateLimitFor returns the token's most recently observed status. ok is
	// false if this token hasn't been used on a request yet.
	RateLimitFor(token string) (snapshot RateLimitSnapshot, ok bool)
}

// ListAccessibleReposRequest is what ListAccessibleRepos needs to ask a
// forge which repos a token can reach.
type ListAccessibleReposRequest struct {
	// InstanceURL is set for Forgejo, empty for GitHub.
	InstanceURL string
	Token       string
}

// ListRunsRequest is what ListRecentRuns needs to poll a tracked repo.
type ListRunsRequest struct {
	// InstanceURL is set for Forgejo, empty for GitHub.
	InstanceURL string
	Identifier  string
	Token       string
	// ETag is the repo's ReconcileETag from the last poll, sent as
	// If-None-Match. Empty on a repo's first poll.
	ETag string
	// KnownRuns is each already-stored run's status/conclusion, keyed by
	// forge run ID -- a GitHub ListRecentRuns skips fetching jobs for a
	// run present here whose status and conclusion still match what's
	// stored, since that call would return data identical to what's
	// already persisted. Forgejo's implementation ignores this; see its
	// own ListRecentRuns doc comment for why it fetches unconditionally.
	KnownRuns map[string]RunState
}

// ListRunsResult is what a reconciliation poll found.
type ListRunsResult struct {
	// NotModified is true when the forge reported nothing changed since
	// ETag (a 304 on GitHub); Runs is empty and ignored in that case.
	NotModified bool
	// ETag is the new value to persist as the repo's ReconcileETag, for
	// If-None-Match on the next poll. Always empty on Forgejo.
	ETag string
	Runs []RunSnapshot
}

// RunSnapshot is a workflow run as reconciliation polling found it on the
// forge, with its jobs and their steps nested -- unlike Run/Job/Step, which
// are flat storage records keyed by ID once persisted.
type RunSnapshot struct {
	ForgeRunID   string
	PipelineName string
	Status       string
	Conclusion   string
	StartedAt    *time.Time
	CompletedAt  *time.Time
	ForgeURL     string
	Branch       string
	SHA          string
	Message      string
	Actor        string
	Jobs         []JobSnapshot
}

// JobSnapshot is a workflow job nested under a RunSnapshot.
type JobSnapshot struct {
	ForgeJobID  string
	Name        string
	Status      string
	Conclusion  string
	QueuedAt    *time.Time
	StartedAt   *time.Time
	CompletedAt *time.Time
	ForgeURL    string
	Steps       []StepSnapshot
}

// StepSnapshot is a job step nested under a JobSnapshot.
type StepSnapshot struct {
	Number      int
	Name        string
	Status      string
	Conclusion  string
	StartedAt   *time.Time
	CompletedAt *time.Time
}

// MaskToken returns a display form of token that reveals at most its last
// four characters, per forge-ingestion/spec.md's "Credential storage"
// requirement.
func MaskToken(token string) string {
	const visible = 4
	if len(token) <= visible {
		return "****"
	}

	return "****" + token[len(token)-visible:]
}
