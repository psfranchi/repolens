// Package scenario provides fixed, deterministic data that drives the UI
// prototype and its tests. No Git, filesystem or storage access.
package scenario

import (
	"fmt"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Scenario is an initial state plus a script of timed events.
type Scenario struct {
	Name   string
	Now    time.Time // the fixed "now" the initial state is built around
	State  *model.State
	Script []model.Event // ascending At, offsets from Now
}

// Worktree IDs used by the journey scenario.
const (
	APIMain      = "api:main"
	APIRateLimit = "api:feat/rate-limit"
	WebMain      = "web:main"
	DocsMain     = "docs:main"
	InfraMain    = "infra:main"
)

// Paths and SHAs referenced by tests and the usability script.
const (
	BucketPath       = "internal/ratelimit/bucket.go"
	CheckoutFormPath = "src/components/CheckoutForm.tsx"
	LongPath         = "src/features/billing/subscriptions/components/__tests__/SubscriptionRenewalBanner.test.tsx"
	CodexCommitSHA   = "a1b2c3d"
	InfraUnseenSHA   = "5d6e7f8"
)

// SaveGap is the longest pause between saves that still counts as one burst.
const SaveGap = 15 * time.Second

// VersionID builds the ID of the seq-th version of a path in a worktree.
func VersionID(worktree, path string, seq int) string {
	return model.VersionID(worktree, path, seq)
}

// ByName returns a named scenario built around now.
func ByName(name string, now time.Time) (Scenario, error) {
	switch name {
	case "journey":
		return Journey(now), nil
	case "agents":
		return Agents(now), nil
	}
	return Scenario{}, fmt.Errorf("unknown scenario %q (available: journey, agents)", name)
}

// Journey is the plan's example user journey: API and web worktrees, a web
// file dirty at startup, an idle project, a clean project with an unseen
// commit, rapid saves, a long path, binary and oversized files, and a script
// where an agent commits a web change and edits the API file again.
func Journey(now time.Time) Scenario {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	s := model.NewState()
	s.Projects = []model.Project{
		{Name: "api", Worktrees: []model.Worktree{
			{ID: APIMain, Project: "api", Branch: "main", Path: "~/src/api", Head: "4e5f6a7"},
			{ID: APIRateLimit, Project: "api", Branch: "feat/rate-limit", Path: "~/src/api-rate-limit", Linked: true, Head: "9f8e7d6"},
		}},
		{Name: "web", Worktrees: []model.Worktree{
			{ID: WebMain, Project: "web", Branch: "main", Path: "~/src/web", Head: "b7c8d9e", DirtyAtStart: []string{CheckoutFormPath}},
		}},
		{Name: "docs", Worktrees: []model.Worktree{
			{ID: DocsMain, Project: "docs", Branch: "main", Path: "~/src/docs", Head: "1a2b3c4"},
		}},
		{Name: "infra", Worktrees: []model.Worktree{
			{ID: InfraMain, Project: "infra", Branch: "main", Path: "~/src/infra", Head: InfraUnseenSHA},
		}},
	}

	// Commits already in history when monitoring started.
	commit(s, model.Commit{SHA: "4e5f6a7", Worktree: APIMain, Subject: "Merge branch 'fix/timeout'", Author: "Dana Ruiz",
		Time: ago(2*time.Hour + 15*time.Minute), Parents: []string{"2d3e4f5", "8a9b0c1"},
		Files: []model.FilePatch{{Path: "internal/http/client.go", Diff: hunks(clientTimeoutDiff)}}}, "api-merge", model.SourceManual)
	commit(s, model.Commit{SHA: "9f8e7d6", Worktree: APIRateLimit, Subject: "feat: add rate limit config", Author: "Dana Ruiz",
		Time: ago(50 * time.Minute), Parents: []string{"4e5f6a7"},
		Files: []model.FilePatch{{Path: "config/ratelimit.yaml", Diff: hunks(rateLimitConfigDiff)}}}, "rl-commit", model.SourceManual)
	commit(s, model.Commit{SHA: "b7c8d9e", Worktree: WebMain, Subject: "feat: checkout form layout", Author: "Lee Park",
		Time: ago(2*time.Hour + 40*time.Minute), Parents: []string{"6f7a8b9"},
		Files: []model.FilePatch{{Path: CheckoutFormPath, Diff: hunks(checkoutLayoutDiff)}}}, "web-commit", model.SourceManual)
	commit(s, model.Commit{SHA: "1a2b3c4", Worktree: DocsMain, Subject: "docs: update install guide", Author: "Sam Okafor",
		Time: ago(3*24*time.Hour + 4*time.Hour), Parents: []string{"0f1e2d3"},
		Files: []model.FilePatch{{Path: "docs/install.md", Diff: hunks(installDocDiff)}}}, "docs-commit", model.SourceManual)
	commit(s, model.Commit{SHA: InfraUnseenSHA, Worktree: InfraMain, Subject: "ci: pin terraform to 1.9.8", Author: "ops-bot",
		Time: ago(time.Hour + 18*time.Minute), Parents: []string{"0c9d8e7"},
		Files: []model.FilePatch{{Path: ".github/workflows/plan.yml", Diff: hunks(terraformPinDiff)}}}, "infra-commit", model.SourceUnknown)
	if w, ok := s.Worktree(InfraMain); ok {
		w.UnseenCommits = []string{InfraUnseenSHA}
	}

	// api feat/rate-limit: a partially staged file, a burst of rapid saves and
	// an agent turn.
	mw := version(APIRateLimit, "internal/http/middleware.go", 1, ago(16*time.Minute), middlewareDiff)
	mw.From, mw.To, mw.State = "Index", "working tree", model.PartiallyStaged
	s.Versions[mw.ID] = mw
	s.Activities = append(s.Activities,
		model.Activity{ID: "rl-stage", Worktree: APIRateLimit, Type: model.ActivityStage, Source: model.SourceManual,
			Start: ago(18 * time.Minute), End: ago(18 * time.Minute), Files: []string{mw.Path}, VersionIDs: []string{mw.ID},
			Summary: "staged part of middleware.go"},
		model.Activity{ID: "rl-mw-save", Worktree: APIRateLimit, Type: model.ActivitySave, Source: model.SourceManual,
			Start: mw.ObservedAt, End: mw.ObservedAt, Saves: []time.Time{mw.ObservedAt}, Files: []string{mw.Path}, VersionIDs: []string{mw.ID}},
	)

	var saves []model.Save
	for i := 0; i < 6; i++ {
		saves = append(saves, model.Save{Worktree: APIRateLimit, Path: BucketPath, Source: model.SourceManual,
			At: ago(11*time.Minute + 50*time.Second).Add(time.Duration(i*8) * time.Second)})
	}
	burst := model.GroupSaves(saves, SaveGap, "rl-bucket")
	b1 := version(APIRateLimit, BucketPath, 1, saves[len(saves)-1].At, bucketV1Diff)
	b1.From = "HEAD 9f8e7d6"
	s.Versions[b1.ID] = b1
	for i := range burst {
		burst[i].VersionIDs = []string{b1.ID}
	}
	s.Activities = append(s.Activities, burst...)

	bt := version(APIRateLimit, "internal/ratelimit/bucket_test.go", 1, ago(9*time.Minute+40*time.Second), bucketTestDiff)
	bt.From = "HEAD 9f8e7d6"
	s.Versions[bt.ID] = bt
	s.Activities = append(s.Activities, model.Activity{ID: "rl-claude", Worktree: APIRateLimit, Type: model.ActivityAgent,
		Source: model.SourceClaude, Start: ago(10 * time.Minute), End: bt.ObservedAt, Files: []string{bt.Path},
		VersionIDs: []string{bt.ID}, Summary: "Edit bucket_test.go: add table tests for Bucket.Take"})

	// web main: a file dirty at startup, a long path, a binary and an
	// oversized generated file.
	cf := version(WebMain, CheckoutFormPath, 1, ago(25*time.Minute), checkoutDirtyDiff)
	cf.From = "At startup (dirty)"
	lp := version(WebMain, LongPath, 1, ago(24*time.Minute), longPathDiff)
	lp.From = "HEAD b7c8d9e"
	logo := version(WebMain, "public/logo.png", 1, ago(23*time.Minute), "")
	logo.From = "HEAD b7c8d9e"
	logo.Diff = model.Diff{Unavailable: "binary file (PNG image)", Size: 48213}
	gen := version(WebMain, "src/generated/api-client.ts", 1, ago(22*time.Minute), "")
	gen.From = "HEAD b7c8d9e"
	gen.Diff = model.Diff{Unavailable: "generated file over the 1 MB preview limit", Size: 2457600}
	for _, v := range []model.FileVersion{cf, lp, logo, gen} {
		s.Versions[v.ID] = v
		src := model.SourceManual
		if v.ID == gen.ID {
			src = model.SourceUnknown
		}
		s.Activities = append(s.Activities, model.Activity{ID: "web-save-" + v.Path, Worktree: WebMain, Type: model.ActivitySave,
			Source: src, Start: v.ObservedAt, End: v.ObservedAt, Saves: []time.Time{v.ObservedAt}, Files: []string{v.Path},
			VersionIDs: []string{v.ID}})
	}

	return Scenario{Name: "journey", Now: now, State: s, Script: journeyScript(now)}
}

func journeyScript(now time.Time) []model.Event {
	commitAt := 30 * time.Second
	codex := model.Commit{SHA: CodexCommitSHA, Worktree: WebMain, Subject: "fix: validate postcode before submit",
		Author: "codex", Time: now.Add(commitAt), Parents: []string{"b7c8d9e"},
		Files: []model.FilePatch{
			{Path: "src/lib/postcode.ts", Diff: hunks(postcodeDiff)},
			{Path: "src/lib/postcode.test.ts", Diff: hunks(postcodeTestDiff)},
		}}

	editAt := 45 * time.Second
	b2 := version(APIRateLimit, BucketPath, 2, now.Add(editAt), bucketV2Diff)
	return []model.Event{
		{At: commitAt, Commit: &codex, Activity: model.Activity{ID: "web-codex-commit", Worktree: WebMain,
			Type: model.ActivityCommit, Source: model.SourceCodex, Start: codex.Time, End: codex.Time,
			Files: []string{"src/lib/postcode.ts", "src/lib/postcode.test.ts"}, CommitSHA: codex.SHA, Summary: codex.Subject}},
		{At: editAt, Version: &b2, Activity: model.Activity{ID: "rl-bucket-v2", Worktree: APIRateLimit,
			Type: model.ActivitySave, Source: model.SourceCodex, Start: b2.ObservedAt, End: b2.ObservedAt,
			Saves: []time.Time{b2.ObservedAt}, Files: []string{BucketPath}, VersionIDs: []string{b2.ID}}},
	}
}

func commit(s *model.State, c model.Commit, activityID string, src model.Source) {
	s.Commits[c.SHA] = c
	var files []string
	for _, f := range c.Files {
		files = append(files, f.Path)
	}
	s.Activities = append(s.Activities, model.Activity{ID: activityID, Worktree: c.Worktree, Type: model.ActivityCommit,
		Source: src, Start: c.Time, End: c.Time, Files: files, CommitSHA: c.SHA, Summary: c.Subject})
}

func version(worktree, path string, seq int, at time.Time, diff string) model.FileVersion {
	return model.FileVersion{ID: VersionID(worktree, path, seq), Worktree: worktree, Path: path, Seq: seq,
		ObservedAt: at, Diff: hunks(diff)}
}

func hunks(text string) model.Diff { return model.Diff{Hunks: model.ParseHunks(text)} }
