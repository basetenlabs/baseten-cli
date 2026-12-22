// A CLI process for the omp token helper test, isolated from the system keyring.
package main

import (
	"context"
	"os"

	"github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/zalando/go-keyring"
)

func main() {
	keyring.MockInit()
	cmd.VerifyRunners()
	if cmd.Execute(context.Background(), cmd.ExecuteOptions{}) != nil {
		os.Exit(1)
	}
}
