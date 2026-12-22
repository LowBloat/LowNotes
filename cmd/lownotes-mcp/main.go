// lownotes-mcp is what AI apps start: stdio on one side, the running LowNotes on
// the other. See internal/mcplink.
package main

import (
	"log/slog"
	"os"

	"lownotes/internal/local"
	"lownotes/internal/mcplink"
)

func main() {
	level := slog.LevelWarn
	if name := os.Getenv("LOWNOTES_LOG"); name != "" {
		_ = level.UnmarshalText([]byte(name)) // stdout is for the AI app
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	token, err := mcplink.Token((&local.Secrets{}).Get)
	os.Exit(mcplink.Run(token, err, os.Stdin, os.Stdout))
}
