// Command repolens is a local-first terminal monitor for Git repositories,
// worktrees and coding-agent activity. With paths it watches those
// repositories live; without, it plays the fixture scenario.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/psfranchi/repolens/internal/gitsrc"
	"github.com/psfranchi/repolens/internal/model"
	"github.com/psfranchi/repolens/internal/scenario"
	"github.com/psfranchi/repolens/internal/ui"
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: repolens [flags] [path...]\n\nWith paths, watch those Git repositories live; without, play a fixture scenario.")
		flag.PrintDefaults()
	}
	name := flag.String("scenario", "journey", "fixture scenario to load (no paths only)")
	clock := flag.String("clock", "2026-12-10T14:20", "fixture: fixed \"now\" (YYYY-MM-DDTHH:MM, local time) so elapsed times are deterministic")
	speed := flag.Float64("speed", 1, "fixture: playback speed of scripted events (0 = only the '.' key steps them)")
	interval := flag.Duration("interval", time.Second, "live: how often each checkout is polled")
	flag.Parse()

	if paths := flag.Args(); len(paths) > 0 {
		for _, f := range []string{"scenario", "clock", "speed"} {
			if isSet(f) {
				fail(fmt.Errorf("--%s applies to the fixture scenario only, not to live paths", f))
			}
		}
		if *interval <= 0 {
			fail(fmt.Errorf("--interval must be > 0"))
		}
		runLive(paths, *interval)
		return
	}
	if isSet("interval") {
		fail(fmt.Errorf("--interval applies to live paths only"))
	}
	runFixture(*name, *clock, *speed)
}

func isSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func runFixture(name, clock string, speed float64) {
	now, err := time.ParseInLocation("2006-01-02T15:04", clock, time.Local)
	if err != nil {
		fail(fmt.Errorf("--clock: %w", err))
	}
	if speed < 0 {
		fail(fmt.Errorf("--speed must be ≥ 0"))
	}
	sc, err := scenario.ByName(name, now)
	if err != nil {
		fail(err)
	}
	m := ui.New(ui.Config{State: sc.State, Script: sc.Script, Now: sc.Now, Speed: speed, Name: sc.Name})
	if _, err := tea.NewProgram(m).Run(); err != nil {
		fail(err)
	}
}

func runLive(paths []string, interval time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repos, err := gitsrc.Discover(ctx, paths)
	if err != nil {
		fail(err)
	}
	var p *tea.Program
	// Send returns once the program has exited, which happens before Close.
	c := gitsrc.New(repos, interval, func(_ context.Context, msg any) { p.Send(msg) })
	updates, err := c.Initial(ctx)
	if err != nil {
		fail(err)
	}
	st := model.NewState()
	for _, u := range updates {
		st.ApplyUpdate(u)
	}
	source := fmt.Sprintf("live: %d repo", len(repos))
	if len(repos) != 1 {
		source += "s"
	}
	m := ui.New(ui.Config{State: st, Now: time.Now(), Live: true, LoadDiff: c.LoadDiff, Source: source, Interval: interval})
	p = tea.NewProgram(m)
	c.Start(ctx)
	_, err = p.Run()
	cancel() // Send no longer blocks once the program is done; stop polling first
	c.Close()
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "repolens:", err)
	os.Exit(2)
}
