package auth

import (
	"testing"
	"time"
)

func validClaims() Claims {
	return Claims{
		Subject: "user-1",
		Expiry:  time.Now().Add(time.Hour).Unix(),
		Scope:   "sync",
	}
}

func TestTokenRoundTrip(t *testing.T) {
	token, err := Mint("s3cret", validClaims())
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	verifier := New([]string{"s3cret"}, time.Minute)
	claims, err := verifier.VerifyToken(token)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if claims.Subject != "user-1" {
		t.Fatalf("subject %q", claims.Subject)
	}
}

func TestTamperedPayloadIsRefused(t *testing.T) {
	token, _ := Mint("s3cret", validClaims())
	forgedClaims := validClaims()
	forgedClaims.Subject = "user-2"
	forged, err := Mint("s3cret", forgedClaims)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	// Swap the payload but keep the original signature.
	parts := splitParts(t, token)
	forgedParts := splitParts(t, forged)
	tampered := parts[0] + "." + forgedParts[1] + "." + parts[2]

	verifier := New([]string{"s3cret"}, time.Minute)
	if _, err := verifier.VerifyToken(tampered); err != ErrSignature {
		t.Fatalf("want ErrSignature, got %v", err)
	}
}

func TestExpiredTokenIsRefused(t *testing.T) {
	claims := validClaims()
	claims.Expiry = time.Now().Add(-time.Hour).Unix()
	token, _ := Mint("s3cret", claims)
	verifier := New([]string{"s3cret"}, time.Minute)
	if _, err := verifier.VerifyToken(token); err != ErrExpired {
		t.Fatalf("want ErrExpired, got %v", err)
	}
}

func TestWrongShapeIsMalformed(t *testing.T) {
	verifier := New([]string{"s3cret"}, time.Minute)
	for _, token := range []string{"", "abc", "jwt.a.b", "msync1.not-base64.zz"} {
		if _, err := verifier.VerifyToken(token); err == nil {
			t.Fatalf("%q was accepted", token)
		}
	}
}

func TestRotationAcceptsBothSecrets(t *testing.T) {
	token, _ := Mint("old", validClaims())
	verifier := New([]string{"new", "old"}, time.Minute)
	if _, err := verifier.VerifyToken(token); err != nil {
		t.Fatalf("the previous secret was refused during a rotation: %v", err)
	}
}

func TestScopeIsRequired(t *testing.T) {
	claims := validClaims()
	claims.Scope = "read"
	token, _ := Mint("s3cret", claims)
	verifier := New([]string{"s3cret"}, time.Minute)
	if _, err := verifier.VerifyToken(token); err != ErrScope {
		t.Fatalf("want ErrScope, got %v", err)
	}
}

func splitParts(t *testing.T, token string) [3]string {
	t.Helper()
	var out [3]string
	start := 0
	index := 0
	for i := 0; i < len(token); i++ {
		if token[i] != '.' {
			continue
		}
		out[index] = token[start:i]
		index++
		start = i + 1
	}
	if index != 2 {
		t.Fatalf("token %q does not have three parts", token)
	}
	out[2] = token[start:]
	return out
}
