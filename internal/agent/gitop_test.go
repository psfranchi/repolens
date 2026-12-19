package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psfranchi/repolens/internal/model"
)

// Git operations are classified by effect: red (rewrite, discard) when
// they can lose work or change existing commits, amber (history) when they
// add or share commits, else plain; a chain reports its most severe.
func TestGitOps(t *testing.T) {
	const (
		plain   = model.GitPlain
		history = model.GitHistory
		rewrite = model.GitRewrite
		discard = model.GitDiscard
	)
	cases := []struct {
		cmd   string
		verb  string
		class model.GitClass
	}{
		// history
		{`git commit -m "fix: x"`, "commit", history},
		{`git commit -am "feat: cart total"`, "commit", history},
		{`git -C /repo/wt commit -q -m msg`, "commit", history},
		{`git merge --no-ff feat/x`, "merge", history},
		{`git tag v1.2.0`, "tag", history},
		{`git push`, "push", history},
		{`git push -u origin main`, "push", history},
		{`git pull --rebase origin main`, "pull", history},
		{`git cherry-pick abc1234`, "cherry-pick", history},
		{`git revert HEAD`, "revert", history},
		{`gh pr merge 12 --squash`, "pr merge", history},
		{`cd ../wt && git add -A && git commit -m "x"`, "commit", history},
		{"git commit -m \"$(cat <<'EOF'\nmsg\nEOF\n)\"", "commit", history},
		// rewrite
		{`git commit --amend --no-edit`, "commit", rewrite},
		{`git push --force`, "push", rewrite},
		{`git push -f origin main`, "push", rewrite},
		{`git push --force-with-lease=main origin main`, "push", rewrite},
		{`git push origin +main`, "push", rewrite},
		{`git rebase -i HEAD~3`, "rebase", rewrite},
		{`git rebase --onto main feat`, "rebase", rewrite},
		{`git reset HEAD~1`, "reset", rewrite},
		{`git reset --soft HEAD^`, "reset", rewrite},
		{`git reset origin/main`, "reset", rewrite},
		{`git filter-branch --tree-filter 'rm x' HEAD`, "filter-branch", rewrite},
		{`git branch -f main abc1234`, "branch", rewrite},
		// discard
		{`git reset --hard`, "reset", discard},
		{`git reset --hard origin/main`, "reset", discard},
		{`git checkout -- src/a.go`, "checkout", discard},
		{`git checkout .`, "checkout", discard},
		{`git checkout HEAD src/a.go`, "checkout", discard},
		{`git checkout -f main`, "checkout", discard},
		{`git restore src/a.go`, "restore", discard},
		{`git restore --staged --worktree a.go`, "restore", discard},
		{`git clean -fdx`, "clean", discard},
		{`git stash drop`, "stash", discard},
		{`git stash clear`, "stash", discard},
		{`git branch -D feat/old`, "branch", discard},
		{`git branch -d feat/merged`, "branch", discard},
		{`git push origin --delete feat/old`, "push", discard},
		{`git push origin :feat/old`, "push", discard},
		{`git switch --discard-changes main`, "switch", discard},
		{`git worktree remove --force ../wt`, "worktree", discard},
		// plain
		{`git add -A`, "add", plain},
		{`git status --porcelain`, "status", plain},
		{`git reset`, "reset", plain},
		{`git reset src/a.go`, "reset", plain},
		{`git reset HEAD src/a.go`, "reset", plain},
		{`git reset -- a.go`, "reset", plain},
		{`git restore --staged a.go`, "restore", plain},
		{`git switch main`, "switch", plain},
		{`git checkout main`, "checkout", plain},
		{`git checkout -b feat/x origin/main`, "checkout", plain},
		{`git stash`, "stash", plain},
		{`git stash pop`, "stash", plain},
		{`git worktree add ../wt -b feat`, "worktree", plain},
		{`git fetch --all --prune`, "fetch", plain},
		{`git clean -n`, "clean", plain},
		{`git rebase --abort`, "rebase", plain},
		{`git --no-pager log --oneline -5`, "log", plain},
		// chains, wrappers, nothing
		{`git status && git push --force`, "push", rewrite},
		{`git commit -m x; git reset --hard HEAD~1`, "reset", discard},
		{`git fetch && git pull`, "pull", history},
		{`GIT_EDITOR=true git rebase --continue`, "rebase", rewrite},
		{`bash -c "git push -f"`, "push", rewrite},
		{`/bin/bash -lc 'cd /r && git reset --hard'`, "reset", discard},
		{`/usr/bin/git clean -f`, "clean", discard},
		{`echo "git push --force"`, "", ""},
		{`go test ./... | tee log`, "", ""},
		{`git myalias`, "", ""},
		{`gh pr view 12`, "", ""},
		{`cat <<'EOF' > x.sh` + "\ngit push -f\nEOF", "", ""},
		// heredocs end, here-strings are one word (review v0.1.2 #3)
		{"cat > f <<'EOF'\nx\nEOF\ngit reset --hard", "reset", discard},
		{"cat <<-EOF\n\tgit push -f\n\tEOF\ngit status", "status", plain},
		{"cat <<A <<\"B\"\ngit push -f\nA\ngit reset --hard\nB\ngit push", "push", history},
		{"git rev-parse HEAD <<< x; git push --force", "push", rewrite},
		{"cat <<EOF\ngit push -f", "", ""}, // no delimiter: all body
		// wrappers and keywords (review v0.1.2 #2)
		{`for b in a c; do git branch -D $b; done`, "branch", discard},
		{`if true; then git reset --hard; fi`, "reset", discard},
		{`if git diff --quiet; then :; else git stash drop; fi`, "stash", discard},
		{`! git diff --quiet || git stash drop`, "stash", discard},
		{`while read b; do git branch -D "$b"; done < list`, "branch", discard},
		{`{ git reset --hard; }`, "reset", discard},
		{`git branch --merged | xargs git branch -D`, "branch", discard},
		{`git branch --merged | xargs -n 1 -I {} git branch -d {}`, "branch", discard},
		{`timeout 60 git push --force`, "push", rewrite},
		{`timeout -s KILL 60s git push --force`, "push", rewrite},
		{`sudo -u bob git clean -fdx`, "clean", discard},
		{`sudo --user bob -- git clean -fdx`, "clean", discard},
		{`nice -n 10 git gc --prune=now`, "gc", discard},
		{`env -u X GIT_X=1 git push -f`, "push", rewrite},
		{`exec git push -f`, "push", rewrite},
		{`command git push -f`, "push", rewrite},
		{`bash -e -c 'git reset --hard'`, "reset", discard},
		{`bash --login -c 'git reset --hard'`, "reset", discard},
		{`bash -o pipefail -c 'git push -f | tee log'`, "push", rewrite},
		{`sh -c 'git push -f' sh extra`, "push", rewrite},
		{`bash script.sh git push -f`, "", ""},
		// quoting nests in $( … ) (review v0.1.2 #6)
		{"git commit -m \"$(cat <<'EOF'\nui: handle 6\" panes\n\ngit push --force is now refused\nEOF\n)\"", "commit", history},
		{"git commit -m \"$(cat <<'EOF'\nfix \"quoted\" thing\nEOF\n)\" && git push -f", "push", rewrite},
		{`git commit -m "x $(git rev-parse --short HEAD) \"y\"" && git push -f`, "push", rewrite},
		{"echo `git reset --hard`", "reset", discard},
		{`echo "$(git stash drop)"`, "stash", discard},
		{`git commit -m 'cd /x; git push -f'`, "commit", history},
		{`git status # git push -f`, "status", plain},
		{`git log --grep 'reset --hard'`, "log", plain},
		// per-verb options (review v0.1.2 #5)
		{`git commit -s --amend --no-edit`, "commit", rewrite},
		{`git commit -sm 'x'`, "commit", history},
		{`git commit -m x -o file.go`, "commit", history},
		{`git merge -s ours feat`, "merge", history},
		{`git push -o ci.skip -f`, "push", rewrite},
		{`git cherry-pick -m 1 abc1234`, "cherry-pick", history},
		// rewrite / discard details (review v0.1.2 #8)
		{`git switch -C main`, "switch", rewrite},
		{`git checkout -B main origin/main`, "checkout", rewrite},
		{`git branch -f main`, "branch", rewrite},
		{`git prune`, "prune", discard},
		{`git prune -n`, "prune", plain},
		{`git reset --soft HEAD~1 && git clean -fd`, "clean", discard},
		{`git clean -fd && git reset --soft HEAD~1`, "clean", discard},
		{`git reset file.txt~`, "reset", plain},
		{`git reset @{u}`, "reset", rewrite},
		{`git reset v1.2`, "reset", plain}, // no directory: by shape
		{`git checkout src/main.go`, "checkout", discard},
		{`git checkout src/`, "checkout", discard},
		{`git checkout v1.2`, "checkout", plain},
		{`git checkout -`, "checkout", plain},
		// redirects are not operands
		{`git push origin +main 2>&1 | tail -1`, "push", rewrite},
		{`git checkout main > /dev/null 2>&1`, "checkout", plain},
		{`git checkout main &>/dev/null`, "checkout", plain},
		{`git -c core.x=1 push -f`, "push", rewrite},
		{`git --git-dir=.git reset --hard`, "reset", discard},
		{`git --git-dir .git --work-tree . reset --hard`, "reset", discard},
	}
	if len(cases) < 30 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		got := GitOps(c.cmd, "")
		if got.Verb != c.verb || got.Class != c.class {
			t.Errorf("GitOps(%q) = %+v, want {%s %s}", c.cmd, got, c.verb, c.class)
		}
		if !ValidGitOp(got) {
			t.Errorf("GitOps(%q) = %+v is not valid", c.cmd, got)
		}
	}
}

func TestValidGitOp(t *testing.T) {
	for _, op := range []model.GitOp{{Verb: "push"}, {Verb: "my secret alias", Class: model.GitPlain}, {Verb: "push", Class: "x"}} {
		if ValidGitOp(op) {
			t.Errorf("ValidGitOp(%+v) = true", op)
		}
	}
}

// Every shell parser classifies the raw command, even when the summary is
// the agent's description or the command is cut.
func TestParsersRecordGitOp(t *testing.T) {
	want := model.GitOp{Verb: "push", Class: model.GitRewrite}
	claude := ParseClaude(claudeBash(t, map[string]string{"command": "git push --force origin main", "description": "Publish"}), recv, Options{})
	hook := ParseCodexHook([]byte(`{"session_id": "s", "cwd": "/work/repo", "turn_id": "t1", "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "c2", "tool_input": {"command": ["bash", "-lc", "git push -f"]}, "tool_response": "Exit code: 0"}`), recv, Options{})
	p := NewCodexExecStream("/repo", Options{})
	p.Line([]byte(`{"type":"thread.started","thread_id":"t"}`), recv)
	p.Line([]byte(`{"type":"turn.started"}`), recv)
	p.Line([]byte(`{"type":"item.started","item":{"id":"c","type":"command_execution","command":"bash -lc 'git push origin +main'"}}`), recv)
	exec := p.Line([]byte(`{"type":"item.completed","item":{"id":"c","type":"command_execution","command":"bash -lc 'git push origin +main'","exit_code":0}}`), recv)
	if len(exec) != 1 {
		t.Fatalf("exec emitted %+v", exec)
	}
	for name, e := range map[string]Event{"claude": claude, "codex hook": hook, "codex exec": exec[0]} {
		if e.GitOp != want {
			t.Errorf("%s: GitOp %+v, want %+v", name, e.GitOp, want)
		}
	}
	if claude.Summary != "Publish" {
		t.Errorf("claude summary %q", claude.Summary)
	}
}

// TestGitOpsPathOrRevision: a single operand of checkout / reset is a path
// when it exists from the directory git runs in (cwd, cd, -C), else a
// revision (review v0.1.2 #1, #7).
func TestGitOpsPathOrRevision(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"notes", "src/main.go", "file.txt~"} {
		p := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		cmd, cwd string
		class    model.GitClass
	}{
		{"git checkout notes", dir, model.GitDiscard},
		{"git checkout main", dir, model.GitPlain},
		{"git checkout src/main.go", dir, model.GitDiscard},
		{"git checkout src", dir, model.GitDiscard},
		{"git checkout gone.go", dir, model.GitPlain}, // nothing there: a branch name
		{"git reset main", dir, model.GitRewrite},
		{"git reset v1.2", dir, model.GitRewrite},
		{"git reset notes", dir, model.GitPlain},
		{"git reset file.txt~", dir, model.GitPlain},
		{"cd src && git checkout main.go", dir, model.GitDiscard},
		{"git -C src checkout main.go", dir, model.GitDiscard},
		{"git -C " + dir + " checkout notes", "/elsewhere", model.GitDiscard},
		{"cd $X && git checkout notes", dir, model.GitPlain}, // unknown directory: by shape
		{"git reset main", filepath.Join(dir, "missing"), model.GitPlain},
		{"git reset main", "", model.GitPlain},
	}
	for _, c := range cases {
		if got := GitOps(c.cmd, c.cwd); got.Class != c.class {
			t.Errorf("GitOps(%q, %q) = %+v, want %s", c.cmd, c.cwd, got, c.class)
		}
	}
}

// TestGitOpsPathChecksBounded: a command naming many operands checks at
// most maxPathChecks of them on disk.
func TestGitOpsPathChecksBounded(t *testing.T) {
	n := 0
	probe := pathProbe{dir: t.TempDir(), left: &n}
	n = 2
	for range 5 {
		probe.exists("x")
	}
	if n != 0 {
		t.Errorf("left %d", n)
	}
	if _, known := probe.exists("x"); known {
		t.Error("checked past the budget")
	}
}

// BenchmarkShellParse: GitOps and ShellDirs of an ordinary command, as
// ingest runs them on every shell call.
func BenchmarkShellParse(b *testing.B) {
	cwd := b.TempDir()
	cmds := map[string]string{
		"short":  "git status --porcelain",
		"chain":  `cd sub && go test ./... 2>&1 | tail -5 && git add -A && git commit -m "fix: x" && git push`,
		"commit": "git commit -m \"$(cat <<'EOF'\nfeat: a \"quoted\" title\n\nbody line\nEOF\n)\" && git checkout main && git reset main",
		"4KB":    strings.Repeat("git -C sub checkout notes.go; ", 140),
	}
	for name, cmd := range cmds {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				GitOps(cmd, cwd)
				ShellDirs(cmd, cwd)
			}
		})
	}
}
