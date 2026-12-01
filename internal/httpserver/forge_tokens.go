package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/alrayyes/pipeline-analytics/internal/ingestion"
)

type savedForgeTokenDTO struct {
	ID                 string `json:"id"`
	Forge              string `json:"forge"`
	ForgejoInstanceURL string `json:"forgejoInstanceUrl,omitempty"`
	TokenMasked        string `json:"tokenMasked"`
}

func toSavedForgeTokenDTO(t ingestion.SavedToken) savedForgeTokenDTO {
	return savedForgeTokenDTO{
		ID:                 t.ID,
		Forge:              string(t.Forge),
		ForgejoInstanceURL: t.ForgejoInstanceURL,
		TokenMasked:        t.TokenMasked,
	}
}

type saveForgeTokenDTO struct {
	Forge              string `json:"forge"`
	ForgejoInstanceURL string `json:"forgejoInstanceUrl"`
	Token              string `json:"token"`
}

// forgeTokensHandler manages the saved forge tokens. All its routes are session-only, like API tokens and passkeys, and none ever
// returns a token: only its masked form (openapi.yaml, /api/forge-tokens).
type forgeTokensHandler struct {
	store     ingestion.ForgeTokenStore
	registrar *ingestion.Registrar
}

// requireSessionAuth answers 401 unless the request came from a session.
func requireSessionAuth(w http.ResponseWriter, r *http.Request) bool {
	return requireViaSession(w, r, "manage saved tokens")
}

// requireViaSession answers 401 unless the request came from a session, saying
// what the session is needed to do.
// sessionRequiredMessage is what a caller with no session is told when it tries
// to do something that needs one, on the endpoints and through the MCP tools.
func sessionRequiredMessage(to string) string {
	return "a session is required to " + to
}

func requireViaSession(w http.ResponseWriter, r *http.Request, to string) bool {
	info, ok := authInfoFromContext(r)
	if !ok || !info.ViaSession {
		writeError(w, http.StatusUnauthorized, "unauthenticated", sessionRequiredMessage(to))

		return false
	}

	return true
}

func (h *forgeTokensHandler) list(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}

	tokens, err := h.store.ListForgeTokens(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "list saved tokens")

		return
	}

	dtos := make([]savedForgeTokenDTO, 0, len(tokens))
	for _, t := range tokens {
		dtos = append(dtos, toSavedForgeTokenDTO(t))
	}

	writeJSON(w, http.StatusOK, map[string][]savedForgeTokenDTO{"tokens": dtos})
}

func (h *forgeTokensHandler) save(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}

	var in saveForgeTokenDTO
	if !readJSON(w, r, &in) {
		return
	}

	if !validForge(in.Forge) || in.Token == "" || (in.Forge == string(ingestion.ForgeForgejo) && in.ForgejoInstanceURL == "") {
		writeError(w, http.StatusBadRequest, "invalid_body", "forge and token are required, and a Forgejo token needs its instance URL")

		return
	}

	if len(in.Token) > maxTokenLength || len(in.ForgejoInstanceURL) > maxInstanceURLLength {
		writeError(w, http.StatusBadRequest, "invalid_body", "token or instance URL is too long")

		return
	}

	saved, err := h.store.SaveForgeToken(r.Context(), ingestion.Forge(in.Forge), in.ForgejoInstanceURL, in.Token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "save token")

		return
	}

	writeJSON(w, http.StatusOK, toSavedForgeTokenDTO(saved))
}

type tokenReplacementDTO struct {
	RepoID     string `json:"repoId"`
	Identifier string `json:"identifier"`
	Replaced   bool   `json:"replaced"`
	Reason     string `json:"reason,omitempty"`
}

// apply gives the saved token to every repo already tracked on its forge and
// instance.
func (h *forgeTokensHandler) apply(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}

	saved, token, err := h.savedToken(r.Context(), r.PathValue("tokenId"))
	if errors.Is(err, ingestion.ErrSavedTokenNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "saved token not found")

		return
	}

	if err != nil {
		slog.ErrorContext(r.Context(), "read saved token failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, "internal_error", "read saved token")

		return
	}

	results, err := h.registrar.ReplaceToken(r.Context(), saved.Forge, saved.ForgejoInstanceURL, token)
	if err != nil {
		slog.ErrorContext(r.Context(), "apply saved token failed", slog.Any("error", err))
		writeError(w, http.StatusInternalServerError, "internal_error", "apply saved token")

		return
	}

	dtos := make([]tokenReplacementDTO, 0, len(results))
	for _, result := range results {
		dtos = append(dtos, tokenReplacementDTO(result))
	}

	writeJSON(w, http.StatusOK, map[string][]tokenReplacementDTO{"results": dtos})
}

// savedToken is the saved token with the id, masked and in the clear, or
// ingestion.ErrSavedTokenNotFound.
func (h *forgeTokensHandler) savedToken(ctx context.Context, id string) (ingestion.SavedToken, string, error) {
	tokens, err := h.store.ListForgeTokens(ctx)
	if err != nil {
		return ingestion.SavedToken{}, "", fmt.Errorf("list saved tokens: %w", err)
	}

	i := slices.IndexFunc(tokens, func(t ingestion.SavedToken) bool { return t.ID == id })
	if i < 0 {
		return ingestion.SavedToken{}, "", ingestion.ErrSavedTokenNotFound
	}

	token, err := h.store.ForgeToken(ctx, tokens[i].Forge, tokens[i].ForgejoInstanceURL)
	if err != nil {
		return ingestion.SavedToken{}, "", fmt.Errorf("read saved token: %w", err)
	}

	return tokens[i], token, nil
}

func (h *forgeTokensHandler) delete(w http.ResponseWriter, r *http.Request) {
	if !requireSessionAuth(w, r) {
		return
	}

	err := h.store.DeleteForgeToken(r.Context(), r.PathValue("tokenId"))
	if errors.Is(err, ingestion.ErrSavedTokenNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "saved token not found")

		return
	}

	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "delete saved token")

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func validForge(forge string) bool {
	return forge == string(ingestion.ForgeGitHub) || forge == string(ingestion.ForgeForgejo)
}

// givenOrSavedToken is the token a registration or discovery should use: the
// one it carries, else the one saved for its forge and instance. When neither
// exists it is a 400 no_saved_token. The repo endpoints and the MCP tools that
// register or discover repos share it.
func givenOrSavedToken(ctx context.Context, tokens ingestion.ForgeTokenStore, forge, instanceURL, given string) (string, *apiProblem) {
	if given != "" {
		return given, nil
	}

	if tokens != nil {
		token, err := tokens.ForgeToken(ctx, ingestion.Forge(forge), instanceURL)
		if err == nil {
			return token, nil
		}

		if !errors.Is(err, ingestion.ErrSavedTokenNotFound) {
			return "", &apiProblem{http.StatusInternalServerError, "internal_error", "read saved token"}
		}
	}

	return "", &apiProblem{http.StatusBadRequest, "no_saved_token", "no token given and none saved for this forge"}
}
