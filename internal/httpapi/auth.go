package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// Authenticate returns a middleware that admits requests carrying exactly one
// `Authorization: Bearer <token>` header with one of the configured tokens
// (ADR 0032). Everything else is answered with 401 and `WWW-Authenticate: Bearer`.
//
// Digests of the tokens are compared in constant time, so neither the content
// nor the length of a configured token leaks through timing. Tokens are never logged.
func Authenticate(tokens []string) func(http.Handler) http.Handler {
	digests := make([][sha256.Size]byte, len(tokens))
	for i, t := range tokens {
		digests[i] = sha256.Sum256([]byte(t))
	}
	known := func(token string) bool {
		got := sha256.Sum256([]byte(token))
		match := 0
		for i := range digests {
			// No early exit: the time does not depend on which token matched.
			match |= subtle.ConstantTimeCompare(got[:], digests[i][:])
		}
		return match == 1
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r)
			if !ok || !known(token) {
				WriteError(w, CodeUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// bearerToken extracts the token of a request with a single, well-formed
// Authorization header; the scheme name is case-insensitive.
func bearerToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	parts := strings.Fields(values[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}
