package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/core/app"
)

// terminal reports whether a person can answer on stdin.
func terminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// draftApprove shows a fresh draft and asks the person to activate it; without a terminal and an editor
// it leaves the draft for vouch rules accept.
func draftApprove(st store.Store) func(context.Context, app.Proposal) (bool, error) {
	return func(_ context.Context, p app.Proposal) (bool, error) {
		fmt.Println(p.Draft.Summary)
		if !terminal() || os.Getenv("EDITOR") == "" {
			fmt.Printf("vouch: draft written to %s\nreview it, then run in your terminal: vouch rules accept\n", p.DraftPath)
			return false, nil
		}
		if p.Mode == app.AmendRules {
			showDiff(st.RulesPath(p.Repo), p.DraftPath)
		}
		if err := runEditor(p.DraftPath); err != nil {
			return false, err
		}
		return ask("Activate these rules? [y/N] "), nil
	}
}

// acceptApprove asks the person, on their terminal, to activate the pending draft.
func acceptApprove(st store.Store) func(context.Context, app.Proposal) (bool, error) {
	return func(_ context.Context, p app.Proposal) (bool, error) {
		if !terminal() {
			return false, fmt.Errorf("run it in your terminal: vouch rules accept")
		}
		if p.Current != "" {
			showDiff(st.RulesPath(p.Repo), st.DraftPath(p.Repo))
		} else {
			fmt.Print(p.Draft.Markdown)
		}
		return ask("Activate these rules? [y/N] "), nil
	}
}

// runEditor opens path in $EDITOR, which may carry its own arguments.
func runEditor(path string) error {
	c := exec.Command("sh", "-c", `$EDITOR "$1"`, "sh", path)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// ask prints question and reports whether the answer is y.
func ask(question string) bool {
	fmt.Print(question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

// showDiff prints a unified diff of the current rules against the draft.
func showDiff(oldPath, newPath string) {
	out, _ := exec.Command("git", "diff", "--no-index", "--no-color", oldPath, newPath).Output()
	os.Stdout.Write(out)
}
