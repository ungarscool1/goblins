// Command goblins-opencode is the driver in the OpenCode agent image. It runs one session and
// prints it as events, which docs/opencode.md describes.
package main

import (
	"context"
	"flag"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode/driver"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	c := driver.Config{Command: []string{"opencode", "acp"}, Policy: driver.PolicyPath,
		// Neither the prompts nor the token belong in a process listing.
		Prompt: os.Getenv("GOBLINS_PROMPT"), System: os.Getenv("GOBLINS_SYSTEM_PROMPT"),
		Token: core.NewSecret(os.Getenv("GOBLINS_RUN_TOKEN"))}
	flags := flag.NewFlagSet("goblins-opencode", flag.ContinueOnError)
	// Usage would not be an event.
	flags.SetOutput(io.Discard)
	flags.StringVar(&c.Gateway, "gateway", "", "the model gateway, as http://model-gateway:8080")
	flags.StringVar(&c.Model, "model", "", "the model to use, as the gateway knows it")
	flags.StringVar(&c.Resume, "resume", "", "the session to continue")
	flags.BoolVar(&c.Write, "write", false, "let the run edit files")
	flags.StringVar(&c.DataDir, "data", "/opencode-data", "where sessions are kept")
	flags.IntVar(&c.ContextTokens, "context-tokens", 128_000, "the model's context window")
	flags.IntVar(&c.OutputTokens, "output-tokens", 8192, "the longest answer to one request")
	flags.DurationVar(&c.Timeout, "timeout", time.Hour, "when to give up")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return report(driver.Refuse(os.Stdout, err))
	}
	dir, err := os.Getwd()
	if err != nil {
		return report(driver.Refuse(os.Stdout, err))
	}
	c.Workspace = dir
	return report(driver.Run(ctx, c, os.Stdout))
}

func report(err error) int {
	if err != nil {
		return 1
	}
	return 0
}
