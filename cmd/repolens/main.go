// Command repolens is a local-first terminal monitor for Git repositories,
// worktrees and coding-agent activity. Milestone 1 runs on fixture data only.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/scenario"
	"github.com/psfranchi/repolens/internal/ui"
)

func main() {
	name := flag.String("scenario", "journey", "fixture scenario to load")
	clock := flag.String("clock", "2026-12-10T14:20", "fixed \"now\" (YYYY-MM-DDTHH:MM, local time) so elapsed times are deterministic")
	speed := flag.Float64("speed", 1, "playback speed of scripted events (0 = only the '.' key steps them)")
	flag.Parse()

	now, err := time.ParseInLocation("2006-01-02T15:04", *clock, time.Local)
	if err != nil {
		fail(fmt.Errorf("--clock: %w", err))
	}
	if *speed < 0 {
		fail(fmt.Errorf("--speed must be ≥ 0"))
	}
	sc, err := scenario.ByName(*name, now)
	if err != nil {
		fail(err)
	}
	m := ui.New(ui.Config{State: sc.State, Script: sc.Script, Now: sc.Now, Speed: *speed, Name: sc.Name})
	if _, err := tea.NewProgram(m).Run(); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "repolens:", err)
	os.Exit(2)
}
