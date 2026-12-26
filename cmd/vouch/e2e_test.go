package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/tunedev/vouch/internal/core/review"
)

var bin string

func TestMain(m *testing.M) {
	if os.Getenv("VOUCH_TEST_SLEEP") != "" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	dir, _ := os.MkdirTemp("", "vouch-bin-")
	bin = filepath.Join(dir, "vouch")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		os.Stderr.Write(out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type world struct {
	t                            *testing.T
	home, checkout, origin, logs string
	env                          []string
}

const cleanReview = `{"verdict":"ship it","findings":[]}`

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	fakebin, _ := filepath.Abs("testdata/fakebin")
	w := &world{t: t, home: filepath.Join(root, "vouch-home"), checkout: filepath.Join(root, "work", "widget"),
		origin: filepath.Join(root, "remotes", "github.com", "acme", "widget.git"), logs: filepath.Join(root, "logs")}
	os.MkdirAll(w.logs, 0o755)
	w.env = append(os.Environ(),
		"PATH="+fakebin+":"+os.Getenv("PATH"),
		"VOUCH_HOME="+w.home, "HOME="+root, "FAKE_LOGS="+w.logs,
		"GIT_CONFIG_GLOBAL="+filepath.Join(root, ".gitconfig"), "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")

	seed := filepath.Join(root, "seed")
	w.git("", "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "calc.go"), []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	w.git(seed, "add", ".")
	w.git(seed, "commit", "-qm", "seed")
	w.git("", "clone", "-q", "--bare", seed, w.origin)
	w.git("", "clone", "-q", w.origin, w.checkout)
	w.git(w.checkout, "checkout", "-qb", "feat")
	w.commit("feature work")
	w.setCodexOutput(cleanReview)
	return w
}

func (w *world) gitErr(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir, c.Env = dir, w.env
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (w *world) git(dir string, args ...string) string {
	w.t.Helper()
	out, err := w.gitErr(dir, args...)
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (w *world) commit(msg string) string {
	f := filepath.Join(w.checkout, "calc.go")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("// "+msg+"\n")...), 0o644)
	w.git(w.checkout, "commit", "-qam", msg)
	return w.git(w.checkout, "rev-parse", "HEAD")
}

func (w *world) vouch(stdin string, args ...string) (string, string, int) {
	w.t.Helper()
	return w.vouchIn(w.checkout, stdin, args...)
}

func (w *world) vouchIn(dir, stdin string, args ...string) (string, string, int) {
	w.t.Helper()
	c := exec.Command(bin, args...)
	c.Dir, c.Env, c.Stdin = dir, w.env, strings.NewReader(stdin)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return out.String(), errb.String(), code
}

func (w *world) setCodexOutput(js string) {
	os.WriteFile(filepath.Join(w.logs, "codex-output.json"), []byte(js), 0o644)
}
func (w *world) setPR(js string) { os.WriteFile(filepath.Join(w.logs, "pr.json"), []byte(js), 0o644) }

func (w *world) setPRHead(sha string) {
	os.WriteFile(filepath.Join(w.logs, "pr-head"), []byte(sha), 0o644)
}

type payload struct {
	CommitID string `json:"commit_id"`
	Event    string `json:"event"`
	Body     string `json:"body"`
	Comments []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
	} `json:"comments"`
}

func (w *world) payload() (payload, string) {
	b, _ := os.ReadFile(filepath.Join(w.logs, "gh-api.payload"))
	var p payload
	json.Unmarshal(b, &p)
	return p, string(b)
}

const twoFindings = `{"verdict":"two notes","findings":[` +
	`{"path":"calc.go","line":4,"severity":"major","body":"in diff","evidence":"e"},` +
	`{"path":"calc.go","line":99,"severity":"minor","body":"outside","evidence":"e"}]}`

func (w *world) writeRules() {
	dir := filepath.Join(w.home, "repos", "github.com", "acme", "widget")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "rules.md"), []byte("RULE: every function is total.\n"), 0o644)
}

func (w *world) count(name string) int {
	b, _ := os.ReadFile(filepath.Join(w.logs, name))
	return strings.Count(string(b), "\n")
}

func (w *world) reviewDirs() []string {
	m, _ := filepath.Glob(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "reviews", "*"))
	return m
}

func (w *world) meta(dir string) map[string]any {
	b, _ := os.ReadFile(filepath.Join(dir, "meta.json"))
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func TestReviewLocalArchivesEverything(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")

	out, errOut, code := w.vouch("", "review")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "ship it") {
		t.Fatalf("stdout should be review.md, got %q", out)
	}
	dirs := w.reviewDirs()
	if len(dirs) != 1 || !strings.Contains(dirs[0], "local-feat-"+head[:7]) {
		t.Fatalf("review dirs: %v", dirs)
	}
	for _, f := range []string{"review.json", "review.md", "prompt.md", "meta.json"} {
		if _, err := os.Stat(filepath.Join(dirs[0], f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if m := w.meta(dirs[0]); m["head_sha"] != head || m["kind"] != "local" || m["merge_base"] == "" || m["key"] != w.key() {
		t.Errorf("meta: %v", m)
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	for _, want := range []string{"RULE: every function is total.", "+// feature work", "RISK: `Main`", "acme__widget"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	state, _ := os.ReadFile(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "repo.toml"))
	if !strings.Contains(string(state), head) {
		t.Errorf("repo.toml should record indexed commit %s:\n%s", head, state)
	}
}

func TestReviewCacheHitSkipsReviewer(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 1 || !strings.Contains(errOut, "archived review") {
		t.Fatalf("code %d calls %d stderr %s", code, w.count("codex.calls"), errOut)
	}
	w.vouch("", "review", "--refresh")
	if w.count("codex.calls") != 2 || len(w.reviewDirs()) != 2 {
		t.Fatalf("--refresh must re-run and write a new dir")
	}
}

func TestReviewAfterARulesChangeReReviews(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	rules := filepath.Join(w.home, "repos", "github.com", "acme", "widget", "rules.md")
	if err := os.WriteFile(rules, []byte("RULE: every function is short.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 2 {
		t.Fatalf("a review written under other rules must not be reused: code %d calls %d %s", code, w.count("codex.calls"), errOut)
	}
}

func TestReReviewIncludesPrevious(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"first pass verdict","findings":[]}`)
	w.vouch("", "review")
	w.commit("second")
	w.setCodexOutput(cleanReview)
	w.vouch("", "review")
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "Previous review") || !strings.Contains(string(prompt), "first pass verdict") {
		t.Fatalf("second prompt should carry the first review")
	}
}

func TestReviewPRTarget(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")
	base := w.git(w.checkout, "rev-parse", "main")
	w.git(w.checkout, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	w.setPR(`{"number":7,"title":"Add things","body":"desc","url":"https://github.com/acme/widget/pull/7","headRefOid":"` + head + `","baseRefOid":"` + base + `"}`)

	_, errOut, code := w.vouch("", "review", "7")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	dirs := w.reviewDirs()
	m := w.meta(dirs[0])
	if m["kind"] != "pr" || m["base_sha"] != base || m["pr"].(float64) != 7 {
		t.Fatalf("meta %v", m)
	}
}

func TestReviewDefaultsToLocalWhenAheadOfPR(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	prHead := w.git(w.checkout, "rev-parse", "HEAD")
	w.git(w.checkout, "push", "-q", "origin", "HEAD:refs/pull/7/head")
	w.setPR(`{"number":7,"title":"t","body":"","url":"u","headRefOid":"` + prHead + `","baseRefOid":"` + w.git(w.checkout, "rev-parse", "main") + `"}`)
	local := w.commit("unpushed")

	w.vouch("", "review")
	m := w.meta(w.reviewDirs()[0])
	if m["kind"] != "local" || m["head_sha"] != local || m["pr"].(float64) != 7 {
		t.Fatalf("want local review of %s keeping PR 7, got %v", local, m)
	}
}

func TestInvalidOutputArchivedNotRetried(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"x","findings":[{"path":"a.go","line":1,"severity":"catastrophic","body":"b","evidence":"e"}]}`)
	_, errOut, code := w.vouch("", "review")
	if code == 0 || !strings.Contains(errOut, "schema validation") || w.count("codex.calls") != 1 {
		t.Fatalf("code %d calls %d: %s", code, w.count("codex.calls"), errOut)
	}
	dirs := w.reviewDirs()
	if _, err := os.Stat(filepath.Join(dirs[0], "raw-output.txt")); err != nil {
		t.Fatal("raw output must be archived")
	}
	if _, err := os.Stat(filepath.Join(dirs[0], "review.json")); err == nil {
		t.Fatal("invalid output must not produce review.json")
	}
}

func TestTransientFailureRetriedOnce(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	os.WriteFile(filepath.Join(w.logs, "codex.fail-once"), nil, 0o644)
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 2 {
		t.Fatalf("code %d calls %d: %s", code, w.count("codex.calls"), errOut)
	}
	if !w.logHas(func(l map[string]any) bool {
		s, _ := l["stderr"].(string)
		return l["cmd"] == "review" && l["msg"] == "exec failed" && strings.Contains(s, "boom")
	}) {
		t.Fatalf("the failed codex run must be logged with its stderr: %v", w.logLines())
	}
	if !w.logHas(func(l map[string]any) bool { return l["msg"] == "reviewer retry" && l["slug"] == "local-feat" }) {
		t.Fatal("the retry must be logged under the review")
	}
}

func TestMissingRulesFailsWithPath(t *testing.T) {
	w := newWorld(t)
	_, errOut, code := w.vouch("", "review")
	if code == 0 || !strings.Contains(errOut, filepath.Join("github.com", "acme", "widget", "rules.md")) {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if w.count("codex.calls") != 0 {
		t.Fatal("must fail before calling the reviewer")
	}
}

func TestPostInlineAndOutsideDiff(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")
	w.setCodexOutput(twoFindings)
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])
	w.setPRHead(head)

	if _, errOut, code := w.vouch("", "post", id); code == 0 || !strings.Contains(errOut, "--pr") {
		t.Fatalf("local review without PR must ask for --pr: %d %s", code, errOut)
	}
	out, errOut, code := w.vouch("", "post", "--pr", "7", id)
	if code != 0 || !strings.Contains(out, "pullrequestreview-1") {
		t.Fatalf("code %d: %s %s", code, out, errOut)
	}
	p, b := w.payload()
	if p.CommitID != head || p.Event != "COMMENT" || len(p.Comments) != 1 || p.Comments[0].Line != 4 || !strings.Contains(p.Body, "calc.go:99") {
		t.Fatalf("payload %s", b)
	}
	args, _ := os.ReadFile(filepath.Join(w.logs, "gh-api.args"))
	if !strings.Contains(string(args), "repos/acme/widget/pulls/7/reviews") || !strings.Contains(string(args), "--method POST") {
		t.Fatalf("args %s", args)
	}
	view, _ := os.ReadFile(filepath.Join(w.logs, "gh-pr-view.args"))
	if !strings.Contains(string(view), "pr view 7 -R github.com/acme/widget") {
		t.Fatalf("pr view must name the PR and repo: %s", view)
	}
	if m := w.meta(w.reviewDirs()[0]); m["posted_url"] == nil {
		t.Fatal("posted_url must be recorded in meta.json")
	}
}

func TestPostRefusesWhenPRHeadMoved(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	head := w.git(w.checkout, "rev-parse", "HEAD")
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])
	other := w.git(w.checkout, "rev-parse", "main")
	w.setPRHead(other)

	_, errOut, code := w.vouch("", "post", "--pr", "7", id)
	want := "review " + id + " is of " + head[:7] + " but PR #7 head is " + other[:7] + ": push, then run vouch review again"
	if code == 0 || !strings.Contains(errOut, want) {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if w.count("gh-api.calls") != 0 {
		t.Fatal("must not publish a review of another head")
	}
}

func TestPost422MovesEveryFindingToBody(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(twoFindings)
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])
	w.setPRHead(w.git(w.checkout, "rev-parse", "HEAD"))
	os.WriteFile(filepath.Join(w.logs, "gh-api.fail-422-once"), nil, 0o644)

	out, errOut, code := w.vouch("", "post", "--pr", "7", id)
	if code != 0 || !strings.Contains(out, "pullrequestreview-1") || w.count("gh-api.calls") != 2 {
		t.Fatalf("code %d calls %d: %s %s", code, w.count("gh-api.calls"), out, errOut)
	}
	p, b := w.payload()
	if len(p.Comments) != 0 || !strings.Contains(p.Body, "calc.go:4") || !strings.Contains(p.Body, "calc.go:99") {
		t.Fatalf("retry must be body-only with every finding: %s", b)
	}
}

func TestGateDecisions(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("a repo without rules is not gated: %d %s", code, errOut)
	}
	w.writeRules()
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "run vouch review") {
		t.Fatalf("no review: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"blocker","body":"drops data","evidence":"e"}]}`)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "drops data") {
		t.Fatalf("blocker: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review", "--refresh")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
		t.Fatalf("unacked: %d %s", code, errOut)
	}
	if out, errOut, code := w.vouch("", "ack"); code != 0 || !strings.Contains(out, "meh") {
		t.Fatalf("ack: %d %s %s", code, out, errOut)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("acked: %d %s", code, errOut)
	}
}

func TestAckSurvivesMessageOnlyAmend(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review")
	w.vouch("", "ack")
	w.git(w.checkout, "commit", "-q", "--amend", "-m", "reworded")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("ack must follow the review across a same-tree amend: %d %s", code, errOut)
	}
}

func TestAckWithoutReviewFails(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "ack"); code != 1 || !strings.Contains(errOut, "no review for") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestHookDeniesAckFromClaude(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("vouch ack", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "only the user") {
		t.Fatalf("code %d out %s", code, out)
	}
}

func TestGateBlocksAfterNewCommit(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	w.commit("later")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review for") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func hookInput(cmd, cwd string) string {
	b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "cwd": cwd})
	return string(b)
}

func TestHookDeniesPushWithoutReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	out, _, code := w.vouch(hookInput("git add . && git push origin feat", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "no review for") {
		t.Fatalf("code %d out %s", code, out)
	}
	w.vouch("", "review")
	if out, _, _ := w.vouch(hookInput("git push", w.checkout), "hook"); out != "" {
		t.Fatalf("clean review must allow, got %s", out)
	}
	if out, _, _ := w.vouch(hookInput("ls -la", w.checkout), "hook"); out != "" {
		t.Fatalf("non-push must pass through, got %s", out)
	}
}

func TestHookAllowsOutsideGitRepo(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("git push", t.TempDir()), "hook")
	if code != 0 || out != "" {
		t.Fatalf("code %d out %s", code, out)
	}
}

func TestInstallHookWritesGlobalSettings(t *testing.T) {
	w := newWorld(t)
	w.vouch("", "install-hook")
	out, _, _ := w.vouch("", "install-hook")
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(w.home), ".claude", "settings.json"))
	if !strings.Contains(out, "already present") || strings.Count(string(b), " hook\"") != 2 {
		t.Fatalf("out %s settings %s", out, b)
	}
}

func (w *world) logLines() []map[string]any {
	b, _ := os.ReadFile(filepath.Join(w.home, "logs", "vouch.jsonl"))
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(l), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (w *world) logHas(match func(map[string]any) bool) bool {
	for _, l := range w.logLines() {
		if match(l) {
			return true
		}
	}
	return false
}

func TestReviewStepsLoggedUnderTheReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	done := map[string]map[string]any{}
	for _, l := range w.logLines() {
		if l["cmd"] == "review" && l["msg"] == "step done" {
			done[l["step"].(string)] = l
		}
	}
	for _, s := range []string{"resolve", "prepare", "index", "diff", "facts", "review", "parse", "save"} {
		if done[s] == nil {
			t.Fatalf("no step done record for %s", s)
		}
	}
	for _, s := range []string{"index", "review", "save"} {
		l := done[s]
		if l["repo"] != "github.com/acme/widget" || l["slug"] != "local-feat" || l["head_sha"] == nil {
			t.Errorf("%s record not namespaced: %v", s, l)
		}
	}
	if id, _ := done["save"]["review_id"].(string); !strings.HasSuffix(w.reviewDirs()[0], id) || id == "" {
		t.Errorf("save record review_id %q does not match %s", id, w.reviewDirs()[0])
	}
}

// key is the review key of the checkout's HEAD against origin/main.
func (w *world) key() string {
	mb := w.git(w.checkout, "merge-base", "origin/main", "HEAD")
	return w.git(w.checkout, "rev-parse", "HEAD^{tree}")[:12] + "-" + w.git(w.checkout, "rev-parse", mb+"^{tree}")[:12]
}

func TestMessageOnlyAmendReusesReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	w.git(w.checkout, "commit", "-q", "--amend", "-m", "reworded")
	_, errOut, code := w.vouch("", "review")
	if code != 0 || w.count("codex.calls") != 1 || !strings.Contains(errOut, "archived review") {
		t.Fatalf("amend must hit the cache: code %d calls %d %s", code, w.count("codex.calls"), errOut)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("gate after amend: %d %s", code, errOut)
	}
	w.commit("real change")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review for "+w.key()) {
		t.Fatalf("gate after code change: %d %s", code, errOut)
	}
}

func TestReviewPRWhoseHeadIsNotLocal(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	other := filepath.Join(t.TempDir(), "other")
	w.git("", "clone", "-q", w.origin, other)
	os.WriteFile(filepath.Join(other, "calc.go"), []byte("package calc\n\n// remote only\n"), 0o644)
	w.git(other, "commit", "-qam", "remote only")
	head := w.git(other, "rev-parse", "HEAD")
	w.git(other, "push", "-q", "origin", "HEAD:refs/pull/8/head")
	w.setPR(`{"number":8,"title":"t","body":"","url":"u","headRefOid":"` + head + `","baseRefOid":"` + w.git(w.checkout, "rev-parse", "main") + `"}`)

	_, errOut, code := w.vouch("", "review", "8")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if m := w.meta(w.reviewDirs()[0]); m["key"] == "" || m["head_sha"] != head {
		t.Fatalf("meta %v", m)
	}
	if !w.logHas(func(l map[string]any) bool { return l["msg"] == "cache key unavailable" }) {
		t.Fatal("an uncomputable local key must be logged as a cache miss")
	}
}

func (w *world) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (w *world) lockPath() string { return filepath.Join(w.home, "running", w.key()+".lock") }

func (w *world) waitFor(what string, cond func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	w.t.Fatalf("timed out waiting for %s", what)
}

func (w *world) writeLock(pid int, started time.Time) {
	os.MkdirAll(filepath.Join(w.home, "running"), 0o755)
	os.WriteFile(w.lockPath(), []byte(fmt.Sprintf("%d %s\n", pid, started.Format(time.RFC3339))), 0o644)
}

// holdLock holds the flock on the key's lock file from this process until the test ends.
func (w *world) holdLock(started time.Time) {
	w.writeLock(os.Getpid(), started)
	f, err := os.Open(w.lockPath())
	if err != nil {
		w.t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { f.Close() })
}

// lockHeld reports whether some process holds the flock on the key's lock file.
func (w *world) lockHeld() bool { return flocked(w.lockPath()) }

// anyLockHeld reports whether some process holds the flock on any lock file under running/.
func (w *world) anyLockHeld() bool {
	locks, _ := filepath.Glob(filepath.Join(w.home, "running", "*.lock"))
	for _, l := range locks {
		if flocked(l) {
			return true
		}
	}
	return false
}

func flocked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	return true
}

func TestBackgroundReviewRunsDetached(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	_, errOut, code := w.vouch("", "review", "--background")
	if code != 0 || !strings.Contains(errOut, "started") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	w.waitFor("detached review", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("gate after background review: %d %s", code, errOut)
	}
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "reviewed") {
		t.Fatalf("second launch must see the review: %s", errOut)
	}
	if !w.logHas(func(l map[string]any) bool {
		return l["detached"] == true && l["msg"] == "step done" && l["step"] == "save" && l["key"] == w.key()
	}) {
		t.Fatal("the detached run must log under its key")
	}
}

func TestBackgroundNotOptedInDoesNothing(t *testing.T) {
	w := newWorld(t)
	_, errOut, code := w.vouch("", "review", "--background")
	if code != 0 || !strings.Contains(errOut, "not opted in") || w.lockHeld() {
		t.Fatalf("code %d: %s", code, errOut)
	}
}

func TestBackgroundFailureIsReportedByGate(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.setCodexOutput(`not json`)
	w.vouch("", "review", "--background")
	failed := filepath.Join(w.home, "failed", w.key())
	w.waitFor("failure marker", func() bool { return w.exists(failed) && !w.lockHeld() })
	log := filepath.Join(w.home, "logs", w.key()+".log")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "failed, see "+log) {
		t.Fatalf("gate: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "schema validation") {
		t.Fatalf("log must hold the failure:\n%s", b)
	}
}

func TestGateReportsRunningReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.holdLock(time.Now().Add(-3 * time.Minute))
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "running for 3m") {
		t.Fatalf("gate: %d %s", code, errOut)
	}
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "running") {
		t.Fatalf("launch while running: %s", errOut)
	}
}

func TestStaleLockIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dead := exec.Command("true")
	dead.Run()
	w.writeLock(dead.Process.Pid, time.Now().Add(-time.Hour))
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "started") {
		t.Fatalf("stale lock must be replaced: %s", errOut)
	}
	w.waitFor("review after stale lock", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
}

func TestBackgroundForwardsFlagsAndKeepsReviewOutOfLog(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review", "--background", "--model", "fwd-model")
	w.waitFor("detached review", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
	if got := w.meta(w.reviewDirs()[0])["model"]; got != "fwd-model" {
		t.Fatalf("model not forwarded: %v", got)
	}
	log, _ := os.ReadFile(filepath.Join(w.home, "logs", w.key()+".log"))
	body, _ := os.ReadFile(filepath.Join(w.reviewDirs()[0], "review.md"))
	if len(body) == 0 || strings.Contains(string(log), string(body)) {
		t.Fatalf("review body leaked into the key log:\n%s", log)
	}
}

func TestDetachedRunSkipsWhenHeadMoved(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	_, errOut, code := w.vouch("", "review", "--lock-key", "000000000000-000000000000")
	if code != 0 || len(w.reviewDirs()) != 0 || w.exists(filepath.Join(w.home, "failed", "000000000000-000000000000")) {
		t.Fatalf("code %d reviews %d: %s", code, len(w.reviewDirs()), errOut)
	}
}

func TestOrphanedGrandchildDoesNotHoldTheLock(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	os.WriteFile(filepath.Join(w.logs, "codex.orphan"), nil, 0o644)
	w.vouch("", "review", "--background")
	w.waitFor("detached review", func() bool { return len(w.reviewDirs()) == 1 })
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(w.logs, "codex.orphan.pid")); err == nil {
			exec.Command("kill", strings.TrimSpace(string(b))).Run()
		}
	})
	w.waitFor("lock released after the detached review exits", func() bool { return !w.lockHeld() })
}

func TestGitHooksReviewOnCommitAndGatePush(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	if got := w.git(w.checkout, "config", "core.hooksPath"); got != filepath.Join(w.home, "githooks") {
		t.Fatalf("core.hooksPath = %q", got)
	}
	os.WriteFile(filepath.Join(w.checkout, ".git", "hooks", "pre-commit"),
		[]byte("#!/bin/sh\ntouch \"$FAKE_LOGS/repo-pre-commit\"\n"), 0o755)

	w.commit("before opt-in")
	if !w.exists(filepath.Join(w.logs, "repo-pre-commit")) {
		t.Fatal("the repo's own pre-commit hook must still run")
	}
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a repo that has not opted in must push untouched: %v\n%s", err, out)
	}

	w.writeRules()
	f := filepath.Join(w.checkout, "calc.go")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("// unhooked\n")...), 0o644)
	w.git(w.checkout, "-c", "core.hooksPath=/nonexistent", "commit", "-qam", "unhooked")
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err == nil || !strings.Contains(out, "no review for") {
		t.Fatalf("pre-push must refuse an unreviewed head: %v\n%s", err, out)
	}

	w.commit("after opt-in")
	w.waitFor("post-commit review", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a reviewed head must push: %v\n%s", err, out)
	}
}

func TestGitHooksInstallRefusesForeignHooksPath(t *testing.T) {
	w := newWorld(t)
	w.git("", "config", "--global", "core.hooksPath", "/elsewhere")
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code == 0 || !strings.Contains(errOut, "/elsewhere") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := w.git("", "config", "--global", "core.hooksPath"); got != "/elsewhere" {
		t.Fatalf("core.hooksPath = %q", got)
	}
	if w.exists(filepath.Join(w.home, "githooks")) {
		t.Fatal("a refused install must not create the hooks directory")
	}
}

func TestGitHooksPassArgsAndStdinToRepoHookFromLinkedWorktree(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	os.WriteFile(filepath.Join(w.checkout, ".git", "hooks", "pre-push"),
		[]byte("#!/bin/sh\necho \"$@\" > \"$FAKE_LOGS/pre-push-args\"\ncat > \"$FAKE_LOGS/pre-push-stdin\"\n"), 0o755)
	w.writeRules()

	wt := filepath.Join(filepath.Dir(w.checkout), "widget-wt")
	w.git(w.checkout, "worktree", "add", "-q", "-b", "wt", wt)
	b, _ := os.ReadFile(filepath.Join(wt, "calc.go"))
	os.WriteFile(filepath.Join(wt, "calc.go"), append(b, []byte("// wt\n")...), 0o644)
	w.git(wt, "commit", "-qam", "wt work")
	head := w.git(wt, "rev-parse", "HEAD")
	w.waitFor("post-commit review in the worktree", func() bool { return len(w.reviewDirs()) == 1 && !w.anyLockHeld() })

	if ref, err := w.gitErr(wt, "symbolic-ref", "HEAD"); err != nil || ref != "refs/heads/wt" {
		t.Fatalf("the background review must leave the worktree on its branch: %q %v", ref, err)
	}
	if refs := w.git(w.checkout, "for-each-ref", "refs/vouch"); refs != "" {
		t.Fatalf("the background review must not write refs into the user's repo:\n%s", refs)
	}
	if out, err := w.gitErr(wt, "push", "-q", "origin", "wt"); err != nil {
		t.Fatalf("push from worktree: %v\n%s", err, out)
	}
	args, _ := os.ReadFile(filepath.Join(w.logs, "pre-push-args"))
	if !strings.HasPrefix(string(args), "origin ") {
		t.Fatalf("repo hook args = %q", args)
	}
	stdin, _ := os.ReadFile(filepath.Join(w.logs, "pre-push-stdin"))
	if !strings.HasPrefix(string(stdin), "refs/heads/wt "+head+" ") {
		t.Fatalf("repo hook stdin = %q", stdin)
	}
}

func hookEvent(event, cmd, cwd string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": event, "tool_name": "Bash",
		"tool_input": map[string]any{"command": cmd}, "cwd": cwd})
	return string(b)
}

func TestPostToolUseCommitStartsBackgroundReview(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if out, _, code := w.vouch(hookEvent("PostToolUse", "git add . && git commit -m x", w.checkout), "hook"); code != 0 || out != "" {
		t.Fatalf("code %d out %s", code, out)
	}
	w.waitFor("review started by PostToolUse", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
}

func TestPostToolUseSkipsRepoCoveredByGitHooks(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.git("", "config", "--global", "core.hooksPath", filepath.Join(w.home, "githooks"))
	w.vouch(hookEvent("PostToolUse", "git commit -m x", w.checkout), "hook")
	if w.lockHeld() || len(w.reviewDirs()) != 0 {
		t.Fatal("a repo covered by the git post-commit hook must not get a second review")
	}
	if !w.logHas(func(l map[string]any) bool { return l["outcome"] == "covered by git hook" }) {
		t.Fatal("the skip must be logged")
	}
}

func TestMissingGitNexusNamesConfigKey(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.env = append(w.env, "VOUCH_GITNEXUS_BIN=gitnexus-missing")
	_, errOut, code := w.vouch("", "review")
	want := "set gitnexus_bin in " + filepath.Join(w.home, "config.toml")
	if code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("code %d: %s", code, errOut)
	}
}

func TestConcurrentReviewsOfOneRepoSerialise(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	os.WriteFile(filepath.Join(w.logs, "codex.exclusive"), nil, 0o644)
	codes := make(chan int, 2)
	for range 2 {
		go func() { _, _, code := w.vouch("", "review", "--refresh"); codes <- code }()
	}
	if a, b := <-codes, <-codes; a != 0 || b != 0 {
		t.Fatalf("exit codes %d %d", a, b)
	}
	if w.exists(filepath.Join(w.logs, "codex.overlap")) || w.count("codex.calls") != 2 {
		t.Fatalf("two reviews of one repo ran at once (calls %d)", w.count("codex.calls"))
	}
}

// holdRepoLock holds the flock on the repo's review lock file until the returned release is called.
func (w *world) holdRepoLock() func() {
	os.MkdirAll(filepath.Join(w.home, "running"), 0o755)
	f, err := os.OpenFile(filepath.Join(w.home, "running", "github.com__acme__widget.repo.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		w.t.Fatal(err)
	}
	return func() { f.Close() }
}

func TestDetachedRunWaitsForRepoThenSkipsMovedHead(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	release := w.holdRepoLock()
	first := w.key()
	if _, errOut, _ := w.vouch("", "review", "--background"); !strings.Contains(errOut, "started") {
		t.Fatalf("launch: %s", errOut)
	}
	w.waitFor("detached run to wait for the repo", func() bool {
		return w.logHas(func(l map[string]any) bool { return l["msg"] == "waiting for repo" && l["detached"] == true })
	})
	w.commit("moved on")
	release()
	w.waitFor("detached run to finish", func() bool { return !flocked(filepath.Join(w.home, "running", first+".lock")) })
	if len(w.reviewDirs()) != 0 || w.exists(filepath.Join(w.home, "failed", first)) {
		t.Fatalf("an obsolete detached run must do nothing: reviews %d", len(w.reviewDirs()))
	}
	if !w.logHas(func(l map[string]any) bool { return l["msg"] == "head moved" && l["key"] == first }) {
		t.Fatal("the skip must be logged under the key")
	}
}

func TestGateRefusesOptedInRepoWithoutDefaultBranch(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.git(w.checkout, "update-ref", "refs/remotes/origin/trunk", "origin/main")
	w.git(w.checkout, "remote", "set-head", "origin", "-d")
	w.git(w.checkout, "update-ref", "-d", "refs/remotes/origin/main")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "git remote set-head origin --auto") {
		t.Fatalf("gate: %d %s", code, errOut)
	}
	if _, errOut, code := w.vouch("", "review", "--background"); code != 0 || !strings.Contains(errOut, "snapshot failed") {
		t.Fatalf("background: %d %s", code, errOut)
	}
}

// commitUnhooked commits a change on the current branch of the checkout without running any hook.
func (w *world) commitUnhooked(msg string) {
	f := filepath.Join(w.checkout, "calc.go")
	b, _ := os.ReadFile(f)
	os.WriteFile(f, append(b, []byte("// "+msg+"\n")...), 0o644)
	w.git(w.checkout, "-c", "core.hooksPath=/nonexistent", "commit", "-qam", msg)
}

func TestPrePushGatesThePushedRefs(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	w.writeRules()
	w.git(w.checkout, "checkout", "-q", "main")
	w.git(w.checkout, "tag", "v1")
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "v1", "main"); err != nil {
		t.Fatalf("a tag and an unchanged main must push: %v\n%s", err, out)
	}

	w.git(w.checkout, "checkout", "-qb", "other", "feat")
	w.commitUnhooked("unreviewed")
	w.git(w.checkout, "checkout", "-q", "feat")
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "other"); err == nil || !strings.Contains(out, "no review for") {
		t.Fatalf("an unreviewed branch must not push because HEAD is reviewed: %v\n%s", err, out)
	}
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("the reviewed branch must push: %v\n%s", err, out)
	}
}

func TestHookDeniesPushAfterCommitInOneCommand(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	for _, cmd := range []string{"git commit -qam x && git push", "git commit -m x; gh pr create --fill"} {
		out, _, _ := w.vouch(hookInput(cmd, w.checkout), "hook")
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "commit and push in separate commands") {
			t.Fatalf("%q: out %s", cmd, out)
		}
	}
	if out, _, _ := w.vouch(hookInput("git push && git commit -m x", w.checkout), "hook"); out != "" {
		t.Fatalf("a push before the commit gates the reviewed HEAD: %s", out)
	}
}

func TestBackgroundRefreshReReviews(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	if _, errOut, _ := w.vouch("", "review", "--background", "--refresh"); !strings.Contains(errOut, "started") {
		t.Fatalf("--refresh must start a review despite the archived one: %s", errOut)
	}
	w.waitFor("refreshed review", func() bool { return len(w.reviewDirs()) == 2 && !w.lockHeld() })
}

func TestGitHooksReviewAfterMerge(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	w.writeRules()
	w.git(w.checkout, "checkout", "-qb", "side")
	w.commitUnhooked("side work")
	w.git(w.checkout, "checkout", "-q", "feat")
	w.git(w.checkout, "merge", "-q", "side")
	w.waitFor("post-merge review", func() bool { return len(w.reviewDirs()) == 1 && !w.lockHeld() })
}

func TestGitHooksSkipPerRefHooks(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, "githooks")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "reference-transaction"), []byte("#!/bin/sh\n# vouch-managed\n"), 0o755)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	for _, n := range []string{"reference-transaction", "post-index-change"} {
		if w.exists(filepath.Join(dir, n)) {
			t.Errorf("%s must not be installed: it runs per ref or per index write", n)
		}
	}
}

func TestReviewAndGateLogUnderTheKey(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.vouch("", "review")
	w.vouch("", "gate")
	for _, l := range w.logLines() {
		step, _ := l["step"].(string)
		if l["cmd"] == "review" && step != "" && step != "resolve" && l["key"] != w.key() {
			t.Errorf("review step record without the key: %v", l)
		}
	}
	if !w.logHas(func(l map[string]any) bool {
		return l["cmd"] == "gate" && l["msg"] == "gate" && l["key"] == w.key() && l["repo"] == "github.com/acme/widget"
	}) {
		t.Error("the gate decision must be logged under its repo and key")
	}
}

// signer sets up a signer dir with a fresh key and points the world's vouch at it, signing without sudo.
func (w *world) signer() string {
	w.t.Helper()
	dir := filepath.Join(filepath.Dir(w.home), "signer")
	if err := os.MkdirAll(filepath.Join(dir, "acks"), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "signing_key")).CombinedOutput(); err != nil {
		w.t.Fatalf("ssh-keygen: %v\n%s", err, out)
	}
	pub, err := os.ReadFile(filepath.Join(dir, "signing_key.pub"))
	if err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "allowed_signers"), []byte(`vouch namespaces="vouch-ack" `+strings.TrimSpace(string(pub))+"\n"), 0o644); err != nil {
		w.t.Fatal(err)
	}
	w.env = append(w.env, "VOUCH_SIGNER_DIR="+dir, "VOUCH_SIGNER_CMD="+bin)
	return dir
}

const minorFinding = `{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`

func TestSecureWithoutSignerFails(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.env = append(w.env, "VOUCH_SIGNER_DIR="+filepath.Join(t.TempDir(), "absent"))
	if _, errOut, code := w.vouch("", "secure"); code != 1 || !strings.Contains(errOut, "sudo /usr/local/bin/vouch setup-signer") {
		t.Fatalf("%d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(w.home, "repos", "github.com", "acme", "widget", "repo.toml")); strings.Contains(string(b), "signed") {
		t.Fatal("mode written without a signer")
	}
}

func TestSignedAckAllowsPush(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	if _, errOut, code := w.vouch("", "secure"); code != 0 {
		t.Fatalf("secure: %d %s", code, errOut)
	}
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
		t.Fatalf("unacked: %d %s", code, errOut)
	}
	if _, errOut, code := w.vouch("", "ack"); code != 0 {
		t.Fatalf("ack: %d %s", code, errOut)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*.json.sig")); len(m) != 1 {
		t.Fatalf("want one signature, got %v", m)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("signed ack must allow: %d %s", code, errOut)
	}
	w.vouch("", "review", "--refresh")
	if _, _, code := w.vouch("", "gate"); code != 2 {
		t.Fatal("a refreshed review is a new review and needs a new signature")
	}
}

func TestSignedRepoIgnoresAckJSON(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.signer()
	w.vouch("", "secure")
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	dirs := w.reviewDirs()
	if err := os.WriteFile(filepath.Join(dirs[0], "ack.json"), []byte(`{"acked_at":"2026-10-05T10:00:00Z"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 2 {
		t.Fatalf("ack.json must not count in a signed repo: %d %s", code, errOut)
	}
}

func TestSignedAckRefusesBlockers(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	w.vouch("", "secure")
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"blocker","body":"drops data","evidence":"e"}]}`)
	w.vouch("", "review")
	if out, errOut, code := w.vouch("", "ack"); code != 1 || !strings.Contains(errOut, "fix them before acking") || !strings.Contains(out, "drops data") {
		t.Fatalf("the refused ack must still show the findings: %d %q %s", code, out, errOut)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*")); len(m) != 0 {
		t.Fatalf("nothing may be signed: %v", m)
	}
}

func TestStandardRepoUnchanged(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	out, _, _ := w.vouch("", "ack")
	if f, a := strings.Index(out, "meh"), strings.Index(out, "acknowledged"); f < 0 || a < f || strings.Count(out, "meh") != 1 {
		t.Fatalf("findings must be shown once, before the ack line: %q", out)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("standard repo keeps ack.json acks: %d %s", code, errOut)
	}
	if !w.exists(filepath.Join(w.reviewDirs()[0], "ack.json")) {
		t.Fatal("standard ack must write ack.json")
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*")); len(m) != 0 {
		t.Fatalf("standard ack must not sign: %v", m)
	}
}

func TestHookAckDenialInSignedRepoSaysTerminal(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.signer()
	w.vouch("", "secure")
	out, _, _ := w.vouch(hookInput("vouch ack", w.checkout), "hook")
	if !strings.Contains(out, "in their terminal: vouch ack") || strings.Contains(out, "! vouch ack") {
		t.Fatalf("signed repo: %s", out)
	}
}

func TestHookAckDenialInStandardRepoUsesGateWording(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	const want = "vouch: only the user can acknowledge review findings. Show them the findings and ask them to run: vouch ack (in Claude Code: ! vouch ack)"
	if out, _, _ := w.vouch(hookInput("vouch ack", w.checkout), "hook"); !strings.Contains(out, want) {
		t.Fatalf("standard repo: %s", out)
	}
}

const rulesDraft = `{"markdown":"# Rules\n- every function is total (source: calc.go:3)\n","summary":"read calc.go"}`

// onTerminal runs vouch under a pseudo-terminal (util-linux script), feeding input to it.
func (w *world) onTerminal(input string, args ...string) (string, int) {
	w.t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		w.t.Skip("script (util-linux) not installed")
	}
	cmdline := bin
	for _, a := range args {
		cmdline += " '" + a + "'"
	}
	c := exec.Command("script", "-q", "-e", "-c", cmdline, "/dev/null")
	c.Dir, c.Env, c.Stdin = w.checkout, w.env, strings.NewReader(input)
	out, err := c.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return string(out), code
}

func (w *world) rulesPath() string {
	return filepath.Join(w.home, "repos", "github.com", "acme", "widget", "rules.md")
}

func TestInitDraftsWithoutTerminal(t *testing.T) {
	w := newWorld(t)
	os.WriteFile(filepath.Join(w.checkout, "CLAUDE.md"), []byte("Use ports and adapters.\n"), 0o644)
	w.git(w.checkout, "add", "CLAUDE.md")
	w.git(w.checkout, "commit", "-qm", "docs")
	w.setCodexOutput(rulesDraft)
	out, errOut, code := w.vouch("", "init")
	if code != 0 || !strings.Contains(out+errOut, "vouch rules accept") || !strings.Contains(out+errOut, "read calc.go") {
		t.Fatalf("init: %d %s %s", code, out, errOut)
	}
	if w.exists(w.rulesPath()) || !w.exists(w.rulesPath()+".draft") {
		t.Fatal("init without a terminal must leave a draft and no rules")
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "Use ports and adapters.") || !strings.Contains(string(prompt), "(source: <path>:<line>)") {
		t.Fatalf("init prompt:\n%s", prompt)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("a draft must not opt the repo in: %d %s", code, errOut)
	}
}

func TestAcceptRequiresTerminal(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	if _, errOut, code := w.vouch("", "rules", "accept"); code != 1 || !strings.Contains(errOut, "run it in your terminal") {
		t.Fatalf("%d %s", code, errOut)
	}
	if w.exists(w.rulesPath()) {
		t.Fatal("accept without a terminal activated rules")
	}
}

func TestAcceptOnTerminal(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	kept := "vouch: draft kept at " + w.rulesPath() + ".draft; activate it later with: vouch rules accept"
	if out, code := w.onTerminal("", "rules", "accept"); code != 0 || w.exists(w.rulesPath()) || !strings.Contains(out, kept) {
		t.Fatalf("EOF must not activate and must say where the draft is: code %d\n%s", code, out)
	}
	out, code := w.onTerminal("y\n", "rules", "accept")
	if code != 0 || !w.exists(w.rulesPath()) || !strings.Contains(out, "vouch: rules activated; run vouch review --refresh to review HEAD under them") {
		t.Fatalf("y must activate and point at --refresh: %d %s", code, out)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "no review") {
		t.Fatalf("accepted rules must opt the repo in: %d %s", code, errOut)
	}
}

func TestInitRefusesExistingRules(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "init"); code != 1 || !strings.Contains(errOut, "vouch rules amend") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestInitSchemaViolationKeepsRaw(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(`{"rules":[]}`)
	_, errOut, code := w.vouch("", "init")
	raw := filepath.Join(w.home, "repos", "github.com", "acme", "widget", "rules.raw.txt")
	if code != 1 || !strings.Contains(errOut, raw) || !w.exists(raw) || w.exists(w.rulesPath()+".draft") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestInitSkipsSymlinkedDocs(t *testing.T) {
	w := newWorld(t)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(secret, []byte("SECRET-MARKER\n"), 0o644)
	os.WriteFile(filepath.Join(w.checkout, "CLAUDE.md"), []byte("Use ports and adapters.\n"), 0o644)
	if err := os.Symlink(secret, filepath.Join(w.checkout, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	w.git(w.checkout, "add", "CLAUDE.md", "AGENTS.md")
	w.git(w.checkout, "commit", "-qm", "docs")
	w.setCodexOutput(rulesDraft)
	if out, errOut, code := w.vouch("", "init"); code != 0 {
		t.Fatalf("init: %d %s %s", code, out, errOut)
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "Use ports and adapters.") || strings.Contains(string(prompt), "SECRET-MARKER") {
		t.Fatalf("init prompt:\n%s", prompt)
	}
}

func TestAmendOnTerminal(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	editor := filepath.Join(t.TempDir(), "editor")
	os.WriteFile(editor, []byte("#!/bin/sh\ntrue\n"), 0o755)
	w.env = append(w.env, "EDITOR="+editor)
	w.setCodexOutput(`{"markdown":"RULE: every function is total.\nRULE: canaried rollouts may cite qa1 results. (source: person's request)\n","summary":"added a canary rule"}`)

	out, code := w.onTerminal("n\n", "rules", "amend", "accept canaried base rollouts that cite qa1 results")
	before, _ := os.ReadFile(w.rulesPath())
	if code != 0 || !strings.Contains(out, "+RULE: canaried rollouts") || strings.Contains(string(before), "canaried") {
		t.Fatalf("n must keep the rules: %d\n%s", code, out)
	}
	if !strings.Contains(out, "--- a/rules.md") || !strings.Contains(out, "+++ b/rules.md.draft") {
		t.Fatalf("the diff must name the rules files relative to the state dir:\n%s", out)
	}
	if !w.exists(w.rulesPath() + ".draft") {
		t.Fatal("the draft must stay after n")
	}
	os.Remove(w.rulesPath() + ".draft")
	if out, code := w.onTerminal("y\n", "rules", "amend", "accept canaried base rollouts that cite qa1 results"); code != 0 {
		t.Fatalf("y: %d %s", code, out)
	}
	after, _ := os.ReadFile(w.rulesPath())
	if !strings.Contains(string(after), "canaried rollouts") || !strings.Contains(string(after), "every function is total") {
		t.Fatalf("rules after y:\n%s", after)
	}
	prompt, _ := os.ReadFile(filepath.Join(w.logs, "codex.prompt"))
	if !strings.Contains(string(prompt), "RULE: every function is total.") || !strings.Contains(string(prompt), "cite qa1 results") {
		t.Fatalf("amend prompt:\n%s", prompt)
	}
}

func TestAmendRefusesWithoutRules(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "rules", "amend", "x"); code != 1 || !strings.Contains(errOut, "vouch init") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestHookDeniesRulesAccept(t *testing.T) {
	w := newWorld(t)
	out, _, code := w.vouch(hookInput("vouch rules accept", w.checkout), "hook")
	if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "only the user can activate") {
		t.Fatalf("%d %s", code, out)
	}
	if out, _, _ := w.vouch(hookInput("vouch init", w.checkout), "hook"); out != "" {
		t.Fatalf("init must be allowed: %s", out)
	}
}

func TestHookDeniesPasskeyChanges(t *testing.T) {
	w := newWorld(t)
	for _, cmd := range []string{"sudo /usr/local/bin/vouch passkey add --label ipad", "sudo vouch passkey remove abc", "vouch passkey webhook"} {
		out, _, code := w.vouch(hookInput(cmd, w.checkout), "hook")
		if code != 0 || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "only the user can change passkeys") {
			t.Fatalf("%s: %d %s", cmd, code, out)
		}
	}
	if out, _, _ := w.vouch(hookInput("vouch passkey list", w.checkout), "hook"); out != "" {
		t.Fatalf("list must be allowed: %s", out)
	}
}

// vouchDevNull runs vouch with stdin on /dev/null, as an agent's shell does.
func (w *world) vouchDevNull(args ...string) (string, string, int) {
	w.t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		w.t.Fatal(err)
	}
	defer null.Close()
	c := exec.Command(bin, args...)
	c.Dir, c.Env, c.Stdin = w.checkout, w.env, null
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err = c.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	}
	return out.String(), errb.String(), code
}

// markerEditor sets EDITOR to a script that creates the returned marker file when launched.
func (w *world) markerEditor() string {
	w.t.Helper()
	dir := w.t.TempDir()
	marker := filepath.Join(dir, "launched")
	editor := filepath.Join(dir, "editor")
	os.WriteFile(editor, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)
	w.env = append(w.env, "EDITOR="+editor)
	return marker
}

func TestInitOnDevNullSkipsEditor(t *testing.T) {
	w := newWorld(t)
	marker := w.markerEditor()
	w.setCodexOutput(rulesDraft)
	out, errOut, code := w.vouchDevNull("init")
	if code != 0 || !strings.Contains(out, "run in your terminal: vouch rules accept") {
		t.Fatalf("init: %d %s %s", code, out, errOut)
	}
	if w.exists(marker) {
		t.Fatal("init on /dev/null launched the editor")
	}
}

func TestAcceptOnDevNullRequiresTerminal(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	if _, errOut, code := w.vouchDevNull("rules", "accept"); code != 1 || !strings.Contains(errOut, "run it in your terminal") {
		t.Fatalf("%d %s", code, errOut)
	}
	if w.exists(w.rulesPath()) {
		t.Fatal("accept on /dev/null activated rules")
	}
}

func TestSecondInitRefusesPendingDraft(t *testing.T) {
	w := newWorld(t)
	w.setCodexOutput(rulesDraft)
	w.vouch("", "init")
	before, _ := os.ReadFile(w.rulesPath() + ".draft")
	w.setCodexOutput(`{"markdown":"# Replaced\n","summary":"replaced"}`)
	_, errOut, code := w.vouch("", "init")
	want := "a draft is pending at " + w.rulesPath() + ".draft: review it with vouch rules accept, or delete it to start over"
	if code != 1 || !strings.Contains(errOut, want) {
		t.Fatalf("%d %s", code, errOut)
	}
	if after, _ := os.ReadFile(w.rulesPath() + ".draft"); string(after) != string(before) {
		t.Fatalf("the pending draft changed:\n%s", after)
	}
}

func TestRulesUsage(t *testing.T) {
	w := newWorld(t)
	want := "usage: vouch rules amend \"<intent>\" | accept | edit\n"
	for _, args := range [][]string{{"rules"}, {"rules", "bogus"}} {
		if _, errOut, code := w.vouch("", args...); code != 2 || errOut != want {
			t.Fatalf("%v: %d %q", args, code, errOut)
		}
	}
	if _, errOut, _ := w.vouch(""); !strings.Contains(errOut, "rules amend") {
		t.Fatalf("usage must list rules amend:\n%s", errOut)
	}
}

func TestIndexSizeLoggedAfterAnalyzeAndFacts(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	for _, after := range []string{"analyze", "facts"} {
		if !w.logHas(func(l map[string]any) bool {
			return l["msg"] == "index size" && l["after"] == after && l["lbug_bytes"] == float64(1234) &&
				l["key"] == w.key() && l["repo"] == "github.com/acme/widget"
		}) {
			t.Errorf("no index size record after %s: %v", after, w.logLines())
		}
	}
}

func TestIndexIsAFullRebuildWithoutSearchIndexes(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	calls, err := os.ReadFile(filepath.Join(w.logs, "gitnexus.calls"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "analyze --force --skip-fts --name acme__widget --index-only") {
		t.Fatalf("analyze must force a full rebuild and skip FTS:\n%s", calls)
	}
}

func (w *world) writeConfig(body string) {
	os.MkdirAll(w.home, 0o755)
	os.WriteFile(filepath.Join(w.home, "config.toml"), []byte(body), 0o644)
}

func TestRepoPolicyLetsFindingsBelowThresholdPass(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	w.writeConfig("[repos.\"github.com/acme/widget\"]\ngate_severity = \"major\"\nack_below = false\n")
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	w.vouch("", "review")
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("minor under major must pass without an ack: %d %s", code, errOut)
	}
	w.setCodexOutput(`{"verdict":"no","findings":[{"path":"calc.go","line":4,"severity":"major","body":"leaks","evidence":"e"}]}`)
	w.vouch("", "review", "--refresh")
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "at major or above") {
		t.Fatalf("major must block: %d %s", code, errOut)
	}
}

func TestRepoCommandSetsAndShowsPolicy(t *testing.T) {
	w := newWorld(t)
	w.writeConfig("model = \"m1\"\n")
	if _, errOut, code := w.vouch("", "repo", "set", "gate_severity", "major"); code != 0 {
		t.Fatalf("set: %d %s", code, errOut)
	}
	if _, errOut, code := w.vouch("", "repo", "set", "gate_severity", "huge"); code == 0 || !strings.Contains(errOut, "huge") {
		t.Fatalf("bad value: %d %s", code, errOut)
	}
	out, errOut, code := w.vouch("", "repo")
	if code != 0 || !strings.Contains(out, `gate_severity = "major"  # repo`) || !strings.Contains(out, "ack_below = true  # global") {
		t.Fatalf("show: %d %s %s", code, out, errOut)
	}
	if out, _, _ := w.vouch("", "config"); !strings.Contains(out, "# policy for github.com/acme/widget") || !strings.Contains(out, `model = "m1"`) {
		t.Fatalf("config must show the effective policy:\n%s", out)
	}
	if _, errOut, code := w.vouch("", "repo", "unset", "gate_severity"); code != 0 {
		t.Fatalf("unset: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(w.home, "config.toml")); strings.Contains(string(b), "repos") {
		t.Fatalf("table must be gone:\n%s", b)
	}
	if _, errOut, code := w.vouchIn(t.TempDir(), "", "repo"); code == 0 {
		t.Fatalf("outside a repo must fail: %s", errOut)
	}
}

func TestHookDeniesAgentWritesToVouchHome(t *testing.T) {
	w := newWorld(t)
	edit, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(w.home, "config.toml")}, "cwd": w.checkout})
	for name, in := range map[string]string{
		"edit":     string(edit),
		"redirect": hookInput("echo 'gate_enabled = false' >> "+filepath.Join(w.home, "config.toml"), w.checkout),
		"repo set": hookInput("vouch repo set gate_severity nit", w.checkout),
	} {
		if out, _, _ := w.vouch(in, "hook"); !strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Errorf("%s must be denied: %s", name, out)
		}
	}
	for name, in := range map[string]string{
		"read":      hookInput("cat "+filepath.Join(w.home, "config.toml"), w.checkout),
		"repo show": hookInput("vouch repo", w.checkout),
	} {
		if out, _, _ := w.vouch(in, "hook"); strings.Contains(out, "deny") {
			t.Errorf("%s must be allowed: %s", name, out)
		}
	}
}

func TestPrePushPostsFindingsBelowThreshold(t *testing.T) {
	w := newWorld(t)
	if _, errOut, code := w.vouch("", "install-hook", "--git"); code != 0 {
		t.Fatalf("install: %d %s", code, errOut)
	}
	w.writeRules()
	for _, kv := range [][2]string{{"gate_severity", "major"}, {"ack_below", "false"}, {"post_reviews", "true"}, {"post_wait", "5s"}} {
		if _, errOut, code := w.vouch("", "repo", "set", kv[0], kv[1]); code != 0 {
			t.Fatalf("repo set %s: %d %s", kv[0], code, errOut)
		}
	}
	w.setCodexOutput(`{"verdict":"ok","findings":[{"path":"calc.go","line":4,"severity":"minor","body":"meh","evidence":"e"}]}`)
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	sha := w.git(w.checkout, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(w.logs, "pulls.json"), []byte(fmt.Sprintf(`[{"number":7,"state":"open","head":{"sha":%q}}]`, sha)), 0o644)
	w.setPRHead(sha)
	if out, err := w.gitErr(w.checkout, "push", "-q", "origin", "feat"); err != nil {
		t.Fatalf("a minor finding under major must push without an ack: %v\n%s", err, out)
	}
	w.waitFor("the poster to publish", func() bool { return w.count("gh-api.calls") > 0 })
	if p, raw := w.payload(); p.Event != "COMMENT" || p.CommitID != sha || !strings.Contains(raw, "meh") {
		t.Fatalf("posted review: %s", raw)
	}
	if args, _ := os.ReadFile(filepath.Join(w.logs, "gh-pulls.args")); !strings.Contains(string(args), "repos/acme/widget/commits/"+sha+"/pulls") {
		t.Fatalf("pulls lookup: %s", args)
	}
}

// startAckServer runs vouch ack-server on a free loopback port and returns its base URL.
func (w *world) startAckServer() string {
	w.t.Helper()
	return w.startAckServerWith("")
}

// startAckServerWith is startAckServer with config, a config.toml body, ahead of ack_listen.
func (w *world) startAckServerWith(config string) string {
	w.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		w.t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	w.writeConfig("ack_listen = \"" + addr + "\"\n" + config)
	c := exec.Command(bin, "ack-server")
	var errb bytes.Buffer
	c.Dir, c.Env, c.Stderr = w.checkout, w.env, &errb
	if err := c.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	base := "http://" + addr
	w.waitFor("ack-server to listen", func() bool {
		res, err := http.Get(base + "/")
		if err == nil {
			res.Body.Close()
		}
		return err == nil
	})
	return base
}

func httpGet(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func httpPost(t *testing.T, url, body string) (int, string) {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// remoteAck asks the server for review id's challenge, has d assert over it, and posts the ack with the
// statement edit returns for the server's statement bytes.
func remoteAck(t *testing.T, base, id string, d device, counter uint32, edit func([]byte) []byte) (int, string) {
	t.Helper()
	code, body := httpPost(t, base+"/review/"+id+"/challenge", "{}")
	if code != 200 {
		t.Fatalf("challenge: %d %s", code, body)
	}
	var c struct {
		Statement json.RawMessage `json:"statement"`
		Challenge string          `json:"challenge"`
	}
	if err := json.Unmarshal([]byte(body), &c); err != nil {
		t.Fatal(err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(c.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	cred := d.cred
	cred.Counter = counter
	assertion := virtualwebauthn.CreateAssertionResponse(localRP, d.auth, cred,
		virtualwebauthn.AssertionOptions{Challenge: challenge, RelyingPartyID: localRP.ID})
	b, _ := json.Marshal(map[string]any{"statement": json.RawMessage(edit(c.Statement)), "assertion": json.RawMessage(assertion)})
	return httpPost(t, base+"/review/"+id+"/ack", string(b))
}

func verbatim(b []byte) []byte { return b }

// offsetSignedAt rewrites signed_at to the same instant at +01:00.
func offsetSignedAt(t *testing.T) func([]byte) []byte {
	return func(b []byte) []byte {
		var st review.AckStatement
		if err := json.Unmarshal(b, &st); err != nil {
			t.Fatal(err)
		}
		at := st.SignedAt.In(time.FixedZone("", 3600)).Format(time.RFC3339Nano)
		return []byte(strings.Replace(string(b), st.SignedAt.Format(time.RFC3339Nano), at, 1))
	}
}

func TestRemoteAckLetsThePushThrough(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	_, discord := w.passkeySigner(http.StatusNoContent)
	if _, errOut, code := w.vouch("", "secure"); code != 0 {
		t.Fatalf("secure: %d %s", code, errOut)
	}
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])
	dev := newDevice()
	w.addPasskey(dev, "ipad")
	base := w.startAckServer()

	if list := httpGet(t, base+"/"); !strings.Contains(list, `href="/review/`+id+`"`) {
		t.Fatalf("pending list does not offer %s:\n%s", id, list)
	}
	if code, body := remoteAck(t, base, id, dev, 1, offsetSignedAt(t)); code == 200 || !strings.Contains(body, "reload the page and ack again") {
		t.Fatalf("a re-encoded statement must be refused: %d %s", code, body)
	}
	if code, body := remoteAck(t, base, id, dev, 2, verbatim); code != 200 {
		t.Fatalf("ack: %d %s", code, body)
	}
	if _, errOut, code := w.vouch("", "gate"); code != 0 {
		t.Fatalf("a passkey ack must let the push through: %d %s", code, errOut)
	}
	if list := httpGet(t, base+"/"); strings.Contains(list, id) {
		t.Fatalf("an acked review is still pending:\n%s", list)
	}
	want := "github.com/acme/widget review " + id + " acked with passkey ipad"
	if !slices.Contains(discord.messages(), want) {
		t.Fatalf("discord got %q, want %q", discord.messages(), want)
	}
}

func TestPendingListsOnlyWhatTheGateRefuses(t *testing.T) {
	policy := "[repos.\"github.com/acme/widget\"]\ngate_severity = \"major\"\nack_below = false\n"
	for _, c := range []struct{ name, output, config string }{
		{"clean", cleanReview, ""},
		{"below threshold with ack_below false", minorFinding, policy},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.writeRules()
			w.signer()
			if _, errOut, code := w.vouch("", "secure"); code != 0 {
				t.Fatalf("secure: %d %s", code, errOut)
			}
			w.writeConfig(c.config)
			w.setCodexOutput(c.output)
			w.vouch("", "review")
			if _, errOut, code := w.vouch("", "gate"); code != 0 {
				t.Fatalf("the gate must allow it: %d %s", code, errOut)
			}
			id := filepath.Base(w.reviewDirs()[0])
			if list := httpGet(t, w.startAckServerWith(c.config)+"/"); strings.Contains(list, id) {
				t.Fatalf("a review the gate allows is listed:\n%s", list)
			}
		})
	}
}

func TestRemoteAckIsRefusedForAStandardRepo(t *testing.T) {
	w := newWorld(t)
	w.writeRules()
	dir, _ := w.passkeySigner(http.StatusNoContent)
	w.setCodexOutput(minorFinding)
	w.vouch("", "review")
	id := filepath.Base(w.reviewDirs()[0])
	dev := newDevice()
	w.addPasskey(dev, "ipad")
	base := w.startAckServer()
	if code, body := remoteAck(t, base, id, dev, 1, verbatim); code == 200 || !strings.Contains(body, "passkey acks are for signed repos") {
		t.Fatalf("%d %s", code, body)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "acks", "*")); len(m) != 0 {
		t.Fatalf("nothing may be signed: %v", m)
	}
}

func TestInstallAckServerWritesAndStartsTheUserUnit(t *testing.T) {
	w := newWorld(t)
	calls := filepath.Join(w.logs, "systemctl.calls")
	if out, errOut, code := w.vouch("", "install-ack-server"); code != 0 || !strings.Contains(out, "tailscale serve --bg 8475") {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	unit, err := os.ReadFile(filepath.Join(filepath.Dir(w.home), ".config", "systemd", "user", "vouch-ack-server.service"))
	if err != nil || !strings.Contains(string(unit), "ExecStart=%h/.local/bin/vouch ack-server\n") || !strings.Contains(string(unit), "Restart=on-failure\n") {
		t.Fatalf("unit %s (%v)", unit, err)
	}
	if b, _ := os.ReadFile(calls); !strings.Contains(string(b), "--user enable --now vouch-ack-server.service") {
		t.Fatalf("systemctl calls:\n%s", b)
	}
}

// signedWorld is a signed repo whose review has one minor finding, with the person's webhook set to a fake Discord.
func signedWorld(t *testing.T, status int, withRP bool) (*world, *discordFake) {
	w := newWorld(t)
	w.writeRules()
	dir := w.signer()
	if _, errOut, code := w.vouch("", "secure"); code != 0 {
		t.Fatalf("secure: %d %s", code, errOut)
	}
	d := newDiscord(t, status)
	if err := os.WriteFile(filepath.Join(w.home, "discord_webhook"), []byte(d.url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if withRP {
		os.MkdirAll(filepath.Join(dir, "passkeys"), 0o755)
		os.WriteFile(filepath.Join(dir, "passkeys", "rp.json"), []byte(`{"rp_id":"laptop.tail1.ts.net","origin":"https://laptop.tail1.ts.net"}`), 0o644)
	}
	w.setCodexOutput(minorFinding)
	if _, errOut, code := w.vouch("", "review"); code != 0 {
		t.Fatalf("review: %d %s", code, errOut)
	}
	return w, d
}

func TestGateSendsTheAckLinkOnce(t *testing.T) {
	w, d := signedWorld(t, 204, true)
	for range 2 {
		if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
			t.Fatalf("%d %s", code, errOut)
		}
	}
	id := filepath.Base(w.reviewDirs()[0])
	want := "acme/widget feat: review " + id + " needs your ack. 1 finding(s) below blocker.\nhttps://laptop.tail1.ts.net/review/" + id
	if got := d.messages(); len(got) != 1 || got[0] != want {
		t.Fatalf("messages %q want [%q]", got, want)
	}
}

func TestGateNamesThePushedBranch(t *testing.T) {
	w, d := signedWorld(t, 204, false)
	sha := w.git(w.checkout, "rev-parse", "HEAD")
	in := "refs/heads/release " + sha + " refs/heads/feat " + strings.Repeat("0", 40) + "\n"
	if _, _, code := w.vouch(in, "gate", "--pre-push"); code != 2 {
		t.Fatal("must refuse")
	}
	got := d.messages()
	if len(got) != 1 || !strings.HasPrefix(got[0], "acme/widget release: review ") || strings.Contains(got[0], "https://") {
		t.Fatalf("messages %q", got)
	}
}

func TestGateNamesADetachedHead(t *testing.T) {
	w, d := signedWorld(t, 204, false)
	w.git(w.checkout, "checkout", "-q", "--detach")
	if _, _, code := w.vouch("", "gate"); code != 2 {
		t.Fatal("must refuse")
	}
	if got := d.messages(); len(got) != 1 || !strings.HasPrefix(got[0], "acme/widget (detached): review ") {
		t.Fatalf("messages %q", got)
	}
}

func TestGateWithoutWebhookStaysQuiet(t *testing.T) {
	w, d := signedWorld(t, 204, true)
	os.Remove(filepath.Join(w.home, "discord_webhook"))
	if _, _, code := w.vouch("", "gate"); code != 2 {
		t.Fatal("must refuse")
	}
	if got := d.messages(); len(got) != 0 {
		t.Fatalf("messages %q", got)
	}
}

func TestGatePostFailureKeepsTheRefusal(t *testing.T) {
	w, d := signedWorld(t, 500, true)
	if _, errOut, code := w.vouch("", "gate"); code != 2 || !strings.Contains(errOut, "vouch ack") {
		t.Fatalf("%d %s", code, errOut)
	}
	if len(d.messages()) != 1 {
		t.Fatal("must have tried once")
	}
	d.setStatus(http.StatusNoContent)
	for range 2 {
		if _, errOut, code := w.vouch("", "gate"); code != 2 {
			t.Fatalf("%d %s", code, errOut)
		}
	}
	if got := d.messages(); len(got) != 2 || got[1] != got[0] {
		t.Fatalf("after a failed post the gate must post once more and then stay quiet: %q", got)
	}
}
