package agent

import (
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
	}
	if len(cases) < 30 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		got := GitOps(c.cmd)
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
