// Command mint prints a sync token for local development and smoke tests.
//
// It is the same function the authority calls; having it here means a developer
// does not need a running backend to exercise this service, and a copy of the
// format that cannot drift (it imports the verifier's own package).
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/lonexd3vil/meliora-sync/internal/auth"
)

func main() {
	user := flag.String("user", "", "user id the token is for (required)")
	secret := flag.String("secret", os.Getenv("SYNC_TOKEN_SECRET"), "signing secret (defaults to SYNC_TOKEN_SECRET)")
	ttl := flag.Duration("ttl", time.Hour, "how long the token is valid")
	scope := flag.String("scope", "sync", "token scope")
	flag.Parse()

	if *user == "" {
		fmt.Fprintln(os.Stderr, "mint: -user is required")
		os.Exit(2)
	}
	if *secret == "" {
		fmt.Fprintln(os.Stderr, "mint: -secret or SYNC_TOKEN_SECRET is required")
		os.Exit(2)
	}
	token, err := auth.Mint(*secret, auth.Claims{
		Subject: *user,
		Expiry:  time.Now().Add(*ttl).Unix(),
		Scope:   *scope,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mint: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(token)
}
