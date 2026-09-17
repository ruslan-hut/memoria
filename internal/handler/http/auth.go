package http

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
)

type Scope string

const (
	ScopeVersionsWrite     Scope = "versions:write"
	ScopeVersionsRead      Scope = "versions:read"
	ScopeSubjectsObfuscate Scope = "subjects:obfuscate"
)

const apiKeyHeader = "X-API-Key"

type apiKey struct {
	digest [sha256.Size]byte
	scopes map[Scope]struct{}
}

// KeyStore checks static API keys. Keys are compared by SHA-256 digest in
// constant time, so neither the key length nor a common prefix leaks through
// response timing.
type KeyStore struct {
	keys []apiKey
}

// NewKeyStore builds the store from config: api keys read and write versions,
// obfuscate keys may only obfuscate subjects.
func NewKeyStore(apiKeys, obfuscateKeys []string) *KeyStore {
	s := &KeyStore{}
	s.add(apiKeys, ScopeVersionsWrite, ScopeVersionsRead)
	s.add(obfuscateKeys, ScopeSubjectsObfuscate)
	return s
}

func (s *KeyStore) add(keys []string, scopes ...Scope) {
	for _, k := range keys {
		if k == "" {
			continue
		}
		set := make(map[Scope]struct{}, len(scopes))
		for _, sc := range scopes {
			set[sc] = struct{}{}
		}
		s.keys = append(s.keys, apiKey{digest: sha256.Sum256([]byte(k)), scopes: set})
	}
}

// Allowed reports whether the presented key grants the scope. Every stored key
// is compared, even after a match, to keep timing independent of key position.
func (s *KeyStore) Allowed(presented string, scope Scope) (authenticated, allowed bool) {
	if presented == "" {
		return false, false
	}
	digest := sha256.Sum256([]byte(presented))

	for _, k := range s.keys {
		if subtle.ConstantTimeCompare(digest[:], k.digest[:]) == 1 {
			authenticated = true
			if _, ok := k.scopes[scope]; ok {
				allowed = true
			}
		}
	}

	return authenticated, allowed
}

func (s *KeyStore) Require(scope Scope) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authenticated, allowed := s.Allowed(r.Header.Get(apiKeyHeader), scope)
			switch {
			case !authenticated:
				writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid "+apiKeyHeader)
			case !allowed:
				writeError(w, http.StatusForbidden, "FORBIDDEN", "key does not grant "+string(scope))
			default:
				next.ServeHTTP(w, r)
			}
		})
	}
}
