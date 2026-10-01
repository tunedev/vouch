package main

import (
	"fmt"
	"os"
)

const usage = `usage: vouch <command>

  review [target]     review a change set and archive it
  post <review-id>    publish an archived review to its PR
  gate                exit 0 if HEAD has a clean review
  list                list archived reviews for this repo
  config              print the resolved config
  hook                PreToolUse hook entrypoint (reads JSON on stdin)
  install-hook        add the hook to ~/.claude/settings.json
`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "vouch: config:", err)
		return 1
	}
	switch args[0] {
	case "config":
		fmt.Print(cfg.String())
		return 0
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
}
