package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"github.com/tunedev/vouch/internal/adapters/outbound/store"
	"github.com/tunedev/vouch/internal/core/app"
)

// terminal reports whether stdin and stdout are both terminals, so a person can see and answer.
func terminal() bool {
	return isatty(os.Stdin) && isatty(os.Stdout)
}

// isatty reports whether f is a terminal: the TCGETS ioctl succeeds only on one.
func isatty(f *os.File) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return errno == 0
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
			showDiff(st.RepoDir(p.Repo))
		}
		if err := runEditor(p.DraftPath); err != nil {
			return false, err
		}
		return activate(p.DraftPath), nil
	}
}

// acceptApprove asks the person, on their terminal, to activate the pending draft.
func acceptApprove(st store.Store) func(context.Context, app.Proposal) (bool, error) {
	return func(_ context.Context, p app.Proposal) (bool, error) {
		if !terminal() {
			return false, fmt.Errorf("run it in your terminal: vouch rules accept")
		}
		if p.Current != "" {
			showDiff(st.RepoDir(p.Repo))
		} else {
			fmt.Print(p.Draft.Markdown)
		}
		return activate(st.DraftPath(p.Repo)), nil
	}
}

// runEditor opens path in $EDITOR, which may carry its own arguments.
func runEditor(path string) error {
	c := exec.Command("sh", "-c", `$EDITOR "$1"`, "sh", path)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// activate asks whether to activate the draft at path; on any answer but y it says where the draft stays.
func activate(path string) bool {
	if ask("Activate these rules? [y/N] ") {
		return true
	}
	fmt.Printf("vouch: draft kept at %s; activate it later with: vouch rules accept\n", path)
	return false
}

// ask prints question and reports whether the answer is y.
func ask(question string) bool {
	fmt.Print(question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

// showDiff prints a unified diff of rules.md against rules.md.draft in the repo's state dir.
func showDiff(dir string) {
	c := exec.Command("git", "diff", "--no-index", "--no-color", "rules.md", "rules.md.draft")
	c.Dir = dir
	out, _ := c.Output()
	os.Stdout.Write(out)
}
