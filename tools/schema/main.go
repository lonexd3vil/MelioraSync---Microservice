// Command schema prints the SQL Meliora Sync applies at boot.
//
// It exists so an operator can create the tables ahead of a deploy:
//
//	go run ./tools/schema | npx wrangler d1 execute meliora-sync --remote --file -
//
// The output is the service's own list, not a copy, so they cannot drift.
package main

import (
	"fmt"

	"github.com/lonexd3vil/meliora-sync/internal/index"
)

func main() {
	for _, statement := range index.Schema() {
		fmt.Println(statement + ";")
		fmt.Println()
	}
}
