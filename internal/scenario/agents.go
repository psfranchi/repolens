package scenario

import (
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

// Worktree IDs, session IDs and paths of the agents scenario.
const (
	ShopMain      = "shop:main"
	ShopCart      = "shop:feat/cart"
	ClaudeSession = "c1a2b3c4-builder"
	CodexSession  = "019b-codex-thread"
	ClaudeOther   = "d5e6f7a8-main"
	TotalPath     = "cart/total.go"
	CartPath      = "cart/cart.go"
	LegacyPath    = "util/legacy.go"
	AgentCommit   = "c0ffee1"
	ReviewerAgent = "a7f3c21e9b0d"
)

// Interaction IDs of the agents scenario.
var (
	ClaudeTurn      = model.InteractionID(model.SourceClaude, ClaudeSession, "p-3")
	CodexTurn       = model.InteractionID(model.SourceCodex, CodexSession, "1")
	InterruptedTurn = model.InteractionID(model.SourceClaude, ClaudeOther, "p-1")
	ResumedTurn     = model.InteractionID(model.SourceClaude, ClaudeSession, "p-4")
)

// Agents is live agent monitoring as the UI shows it: two worktrees of one
// project; in feat/cart a Claude builder turn reports a Write and an Edit,
// deletes a file with a shell rm and commits, while a Codex turn patches
// another file and both overlap a go.sum change (a reviewer subagent
// checks the work; its result returns as a tool-less continuation); in main an interrupted
// Claude turn, a manual edit outside any turn and a commit from before
// monitoring started.
func Agents(now time.Time) Scenario {
	at := func(hms string) time.Time {
		t, err := time.Parse("15:04:05", hms)
		if err != nil {
			panic(err)
		}
		return time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, now.Location())
	}
	exit := func(n int) *int { return &n }
	s := model.NewState()
	s.Projects = []model.Project{{Name: "shop", Worktrees: []model.Worktree{
		{ID: ShopMain, Project: "shop", Branch: "main", Path: "~/src/shop", Head: "7a8b9c0"},
		{ID: ShopCart, Project: "shop", Branch: "feat/cart", Path: "~/src/shop-cart", Linked: true, Head: AgentCommit},
	}}}

	claude := model.Interaction{ID: ClaudeTurn, Provider: model.SourceClaude, SessionID: ClaudeSession, Seq: 3,
		Agent: "builder", Model: "claude-sonnet-4-5-20250929", State: model.TurnDone, Start: at("14:12:05"), End: at("14:13:40"),
		Prompt:   "Add a cart total helper with tests, remove the old legacy util and commit.",
		Response: "Added cart/total.go, used it in cart.go, removed util/legacy.go and committed c0ffee1.",
		Tools: []model.ToolCall{
			{At: at("14:12:10"), Tool: "Read", Status: "completed"},
			{At: at("14:12:30"), Tool: "Write", Status: "completed",
				Paths: []model.ReportedFile{{Worktree: ShopCart, Path: TotalPath, Op: "add"}}},
			{At: at("14:12:50"), Tool: "Edit", Status: "completed",
				Paths: []model.ReportedFile{{Worktree: ShopCart, Path: CartPath, Op: "update"}}},
			{At: at("14:13:05"), Tool: "Bash", Summary: "rm util/legacy.go", Status: "completed", ExitCode: exit(0)},
			{At: at("14:13:10"), Tool: "Read", Status: "completed", Agent: "reviewer", AgentID: ReviewerAgent},
			{At: at("14:13:20"), Tool: "Bash", Summary: "Run the cart tests", Status: "completed", ExitCode: exit(0),
				Agent: "reviewer", AgentID: ReviewerAgent},
			{At: at("14:13:35"), Tool: "Bash", Summary: `git commit -am "feat: cart total"`, Status: "completed", ExitCode: exit(0),
				GitOp: model.GitOp{Verb: "commit", Class: model.GitHistory}},
		},
		Reported:  []model.ReportedFile{{Worktree: ShopCart, Path: TotalPath, Op: "add"}, {Worktree: ShopCart, Path: CartPath, Op: "update"}},
		Subagents: []string{"reviewer"},
		Runs:      []model.SubagentRun{{ID: ReviewerAgent, Type: "reviewer", Start: at("14:13:08"), End: at("14:13:30"), Stopped: true}},
	}
	// The reviewer ran in the background: its result came back as a
	// continuation turn without tools (hidden from the timeline).
	resumed := model.Interaction{ID: ResumedTurn, Provider: model.SourceClaude, SessionID: ClaudeSession, Seq: 4,
		Continuation: true, State: model.TurnDone, Start: at("14:13:41"), End: at("14:13:42")}
	// Codex asked a local model (Ollama) to review its patch.
	codex := model.Interaction{ID: CodexTurn, Provider: model.SourceCodex, SessionID: CodexSession, Seq: 1,
		Model: "gpt-5.2", State: model.TurnDone, Start: at("14:12:20"), End: at("14:14:10"),
		Tools: []model.ToolCall{
			{At: at("14:12:40"), Tool: "apply_patch", Status: "completed",
				Paths: []model.ReportedFile{{Worktree: ShopCart, Path: "cart/discount.go", Op: "update"}}},
			{At: at("14:13:00"), Tool: "Bash", Summary: `ollama run qwen3:32b "review cart/discount.go"`, Status: "completed",
				ExitCode: exit(0), LocalLLM: model.LocalLLM{Provider: "ollama", Model: "qwen3:32b"}},
			{At: at("14:13:55"), Tool: "shell", Summary: "go build ./...", Status: "failed", ExitCode: exit(1)},
		},
		Reported: []model.ReportedFile{{Worktree: ShopCart, Path: "cart/discount.go", Op: "update"}},
	}
	interrupted := model.Interaction{ID: InterruptedTurn, Provider: model.SourceClaude, SessionID: ClaudeOther, Seq: 1,
		State: model.TurnInterrupted, Start: at("14:15:30"), End: at("14:16:30"),
		Tools: []model.ToolCall{{At: at("14:16:00"), Tool: "Bash", Summary: "./scripts/gen-docs.sh", Status: "interrupted"}},
	}
	for _, it := range []model.Interaction{claude, resumed, codex, interrupted} {
		s.Interactions[it.ID] = it
	}

	save := func(wt, path string, seq int, hms string, diff string, state model.CommitState) model.FileVersion {
		v := version(wt, path, seq, at(hms), diff)
		v.From, v.State = "HEAD", state
		if state == model.Committed {
			v.CommitSHA = AgentCommit
		}
		s.Versions[v.ID] = v
		return v
	}
	total := save(ShopCart, TotalPath, 1, "14:12:31", cartTotalDiff, model.Committed)
	cart := save(ShopCart, CartPath, 1, "14:12:51", cartUseTotalDiff, model.Committed)
	legacy := save(ShopCart, LegacyPath, 1, "14:13:06", legacyRemovedDiff, model.Committed)
	discount := save(ShopCart, "cart/discount.go", 1, "14:12:41", discountDiff, model.Uncommitted)
	gosum := save(ShopCart, "go.sum", 1, "14:13:25", goSumDiff, model.Uncommitted)
	notes := save(ShopMain, "docs/notes.md", 1, "14:16:10", notesDiff, model.Uncommitted)
	readme := save(ShopMain, "README.md", 1, "14:18:00", readmeDiff, model.Uncommitted)

	activity := func(id string, v model.FileVersion, src model.Source, attr model.Attribution, turns ...string) model.Activity {
		return model.Activity{ID: id, Worktree: v.Worktree, Type: model.ActivitySave, Source: src, Start: v.ObservedAt, End: v.ObservedAt,
			Saves: []time.Time{v.ObservedAt}, Files: []string{v.Path}, VersionIDs: []string{v.ID}, Attribution: attr, Turns: turns}
	}
	agentRow := func(id, wt string, it model.Interaction) model.Activity {
		a := model.Activity{ID: id, Worktree: wt, Type: model.ActivityAgent, Source: it.Provider, Start: it.Start, End: it.End,
			Attribution: model.AttributionReported, Turns: []string{it.ID}}
		for _, f := range it.Reported {
			a.Files = append(a.Files, f.Path)
		}
		return a
	}
	commit(s, model.Commit{SHA: "7a8b9c0", Worktree: ShopMain, Subject: "chore: initial layout", Author: "Lee Park",
		Time: at("13:05:00"), Parents: []string{"0d1e2f3"}, Backfilled: true,
		Files: []model.FilePatch{{Path: "README.md", Diff: hunks(readmeDiff)}}}, "main-pre", model.SourceUnknown)
	s.Activities[len(s.Activities)-1].Attribution = model.AttributionObserved
	s.Commits[AgentCommit] = model.Commit{SHA: AgentCommit, Worktree: ShopCart, Subject: "feat: cart total", Author: "Dana Ruiz",
		Time: at("14:13:36"), Parents: []string{"7a8b9c0"}, Files: []model.FilePatch{
			{Path: TotalPath, Diff: hunks(cartTotalDiff)}, {Path: CartPath, Diff: hunks(cartUseTotalDiff)}, {Path: LegacyPath, Diff: hunks(legacyRemovedDiff)}}}
	s.Activities = append(s.Activities,
		activity("cart-total", total, model.SourceClaude, model.AttributionReported, ClaudeTurn),
		activity("cart-discount", discount, model.SourceCodex, model.AttributionReported, CodexTurn),
		activity("cart-cart", cart, model.SourceClaude, model.AttributionReported, ClaudeTurn),
		activity("cart-legacy", legacy, model.SourceClaude, model.AttributionDuringTurn, ClaudeTurn),
		activity("cart-gosum", gosum, model.SourceUnknown, model.AttributionDuringTurn, ClaudeTurn, CodexTurn),
		model.Activity{ID: "cart-commit", Worktree: ShopCart, Type: model.ActivityCommit, Source: model.SourceClaude,
			Start: at("14:13:36"), End: at("14:13:36"), Files: []string{TotalPath, CartPath, LegacyPath}, CommitSHA: AgentCommit,
			Summary: "feat: cart total", Attribution: model.AttributionDuringTurn, Turns: []string{ClaudeTurn}},
		agentRow("cart#agent-3", ShopCart, claude),
		agentRow("cart#agent-4", ShopCart, resumed),
		agentRow("cart#agent-x1", ShopCart, codex),
		activity("main-notes", notes, model.SourceClaude, model.AttributionDuringTurn, InterruptedTurn),
		agentRow("main#agent-1", ShopMain, interrupted),
		activity("main-readme", readme, model.SourceUnknown, model.AttributionObserved),
	)
	return Scenario{Name: "agents", Now: now, State: s}
}

const cartTotalDiff = `
@@ -0,0 +1,9 @@
+package cart
+
+// Total sums the line prices of a cart, in cents.
+func Total(lines []Line) int64 {
+    var sum int64
+    for _, l := range lines {
+        sum += l.Price * int64(l.Qty)
+    }
+    return sum
+}
`

const cartUseTotalDiff = `
@@ -12,9 +12,5 @@ type Cart struct {
 func (c *Cart) Checkout() Receipt {
-    var sum int64
-    for _, l := range c.Lines {
-        sum += l.Price * int64(l.Qty)
-    }
-    return Receipt{Total: sum}
+    return Receipt{Total: Total(c.Lines)}
 }
`

const legacyRemovedDiff = `
@@ -1,4 +0,0 @@
-package util
-
-// LegacyTotal is kept for the old checkout.
-func LegacyTotal() {}
`

const discountDiff = `
@@ -3,3 +3,6 @@ package cart
 func Discount(total int64) int64 {
-    return 0
+    if total > 10000 {
+        return total / 10
+    }
+    return 0
 }
`

const goSumDiff = `
@@ -1,2 +1,3 @@
 golang.org/x/text v0.21.0 h1:abc=
+golang.org/x/exp v0.0.0-20261201 h1:def=
 golang.org/x/text v0.21.0/go.mod h1:ghi=
`

const notesDiff = `
@@ -0,0 +1,2 @@
+# Notes
+Generated API docs are out of date.
`

const readmeDiff = `
@@ -1,3 +1,4 @@
 # shop
+Run make dev for a local server.
 
 Checkout service.
`
