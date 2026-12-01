package ingestion

import "strings"

// redactedError is a forge error whose message has had the token taken out.
// It unwraps to the original, so errors.Is and errors.As still work.
type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string { return e.message }

func (e *redactedError) Unwrap() error { return e.cause }

// redactToken returns err with token replaced in its message. Every error a
// forge client returns goes through it before anything logs, stores or
// returns it: Forgejo's error body repeats a token it rejects. Surrounding
// whitespace is ignored, because a forge receives the token without it.
func redactToken(err error, token string) error {
	token = strings.TrimSpace(token)
	if err == nil || token == "" || !strings.Contains(err.Error(), token) {
		return err
	}

	return &redactedError{message: strings.ReplaceAll(err.Error(), token, "[redacted]"), cause: err}
}
