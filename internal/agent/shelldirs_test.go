package agent

import (
	"reflect"
	"strings"
	"testing"
)

func TestShellDirs(t *testing.T) {
	const cwd = "/p/repo"
	tests := []struct {
		cmd  string
		dirs []string
		adds []WorktreeAdd
	}{
		{"ls -la", nil, nil},
		{"cd /p/repo.wt && sed -i s/a/b/ x.md", []string{"/p/repo.wt"}, nil},
		{"cd ../repo.wt; git status", []string{"/p/repo.wt"}, nil},
		{`cd "/p/my wt" && make`, []string{"/p/my wt"}, nil},
		{"cd sub && cd ../other", []string{"/p/repo/sub", "/p/repo/other"}, nil},
		{"git -C ../repo.wt add -A && git -C ../repo.wt commit -m x", []string{"/p/repo.wt"}, nil},
		{"git worktree add ../repo.feat -b feat", nil, []WorktreeAdd{{Path: "/p/repo.feat", From: "/p/repo"}}},
		{"git worktree add -b feat --detach /abs/wt main", nil, []WorktreeAdd{{Path: "/abs/wt", From: "/p/repo"}}},
		{"git -C /p/other worktree add wt", []string{"/p/other"}, []WorktreeAdd{{Path: "/p/other/wt", From: "/p/other"}}},
		{"cd /p/repo && git worktree add ../x && cd ../x && npm i", []string{"/p/repo", "/p/x"}, []WorktreeAdd{{Path: "/p/x", From: "/p/repo"}}},
		{"GIT_DIR=x git -C /q status", []string{"/q"}, nil},
		{"cd $HOME && ls", nil, nil},
		{"cd ~/src && ls", nil, nil},
		{"cd - && ls", nil, nil},
		{"echo 'cd /etc' && ls", nil, nil},
		{"cat <<EOF > f\ncd /etc\nEOF", nil, nil},
		{"(cd /p/sub && make) | tee log", []string{"/p/sub"}, nil},
		{"git commit -m 'cd /x'", nil, nil},
		// the shared front-end (review v0.1.2 #9)
		{"sudo git -C /p/other reset --hard", []string{"/p/other"}, nil},
		{"/usr/bin/git -C /p/other log", []string{"/p/other"}, nil},
		{"timeout 5 git -C /p/t fetch", []string{"/p/t"}, nil},
		{"bash -c 'cd /p/other && make'", []string{"/p/other"}, nil},
		{"bash -lc 'cd sub' && git -C x status", []string{"/p/repo/sub", "/p/repo/x"}, nil},
		{"cat > f <<'EOF'\nx\nEOF\ncd /p/after", []string{"/p/after"}, nil},
		{"git commit -m \"$(cat <<'EOF'\nsay \"hi\n\ncd /etc\nEOF\n)\"", nil, nil},
		{"cd $X && git -C rel status", nil, nil},
		{"cd $X && git -C /abs status && cd /p/y && git -C z status", []string{"/abs", "/p/y", "/p/y/z"}, nil},
		{"cd /p/" + strings.Repeat("d/", 70) + " && git -C sub status", nil, nil},
		{"git worktree add --lock --reason why ../repo.feat", nil, []WorktreeAdd{{Path: "/p/repo.feat", From: "/p/repo"}}},
		{"for d in a b; do git -C /p/$d pull; done", nil, nil},
	}
	for _, tc := range tests {
		dirs, adds := ShellDirs(tc.cmd, cwd)
		if !reflect.DeepEqual(dirs, tc.dirs) || !reflect.DeepEqual(adds, tc.adds) {
			t.Errorf("%q:\n dirs %q, want %q\n adds %+v, want %+v", tc.cmd, dirs, tc.dirs, adds, tc.adds)
		}
	}
	if d, a := ShellDirs("cd /x", ""); d != nil || a != nil {
		t.Error("no cwd: resolved anyway")
	}
}
