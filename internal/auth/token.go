// Package auth verifies the short-lived sync tokens the authority mints for a
// signed-in desktop.
//
// The token is deliberately not a JWT: there is no header to negotiate, no
// algorithm to confuse, and no library to keep current. It is a payload, a
// dot and an HMAC — three parts, one meaning.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Prefix names the format so a token from another service is rejected by shape
// rather than by luck.
const Prefix = "msync1"

var (
	// ErrMissing means no token was presented.
	ErrMissing = errors.New("a sync token is required")
	// ErrMalformed means the token is not a token.
	ErrMalformed = errors.New("the sync token is malformed")
	// ErrSignature means the HMAC does not match.
	ErrSignature = errors.New("the sync token signature is not valid")
	// ErrExpired means the token's exp has passed.
	ErrExpired = errors.New("the sync token has expired")
	// ErrScope means the token is not allowed to read or write sync data.
	ErrScope = errors.New("the sync token lacks the sync scope")
)

// Claims is what the authority puts in a token.
type Claims struct {
	// Subject is the user id. Everything this service stores is keyed by it,
	// and it is never taken from a query or a body.
	Subject string `json:"sub"`
	// Expiry is unix seconds.
	Expiry int64 `json:"exp"`
	// Scope must be "sync".
	Scope string `json:"scope"`
}

// Verifier checks tokens against a rotating secret list.
type Verifier struct {
	Secrets [][]byte
	Skew    time.Duration
	Now     func() time.Time
}

// New builds a verifier.
func New(secrets []string, skew time.Duration) *Verifier {
	encoded := make([][]byte, 0, len(secrets))
	for _, secret := range secrets {
		if strings.TrimSpace(secret) != "" {
			encoded = append(encoded, []byte(secret))
		}
	}
	return &Verifier{Secrets: encoded, Skew: skew, Now: time.Now}
}

// Verify reads the Authorization header and returns the claims.
func (v *Verifier) Verify(r *http.Request) (Claims, error) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	raw, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || strings.TrimSpace(raw) == "" {
		return Claims{}, ErrMissing
	}
	return v.VerifyToken(strings.TrimSpace(raw))
}

// VerifyToken checks one token string.
func (v *Verifier) VerifyToken(raw string) (Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] != Prefix {
		return Claims{}, ErrMalformed
	}
	provided, err := hex.DecodeString(parts[2])
	if err != nil {
		return Claims{}, ErrMalformed
	}
	signed := parts[0] + "." + parts[1]
	matched := false
	for _, secret := range v.Secrets {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(signed))
		if subtle.ConstantTimeCompare(provided, mac.Sum(nil)) == 1 {
			matched = true
			break
		}
	}
	if !matched {
		return Claims{}, ErrSignature
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrMalformed
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Claims{}, ErrMalformed
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return Claims{}, ErrMalformed
	}
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	if claims.Expiry == 0 || now().After(time.Unix(claims.Expiry, 0).Add(v.Skew)) {
		return Claims{}, ErrExpired
	}
	if claims.Scope != "sync" {
		return Claims{}, ErrScope
	}
	return claims, nil
}

// Mint produces a token. The authority is expected to mint; this exists so the
// service's tests and the local CLI can prove the format is the one they read.
func Mint(secret string, claims Claims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(Prefix + "." + body))
	return Prefix + "." + body + "." + hex.EncodeToString(mac.Sum(nil)), nil
}
