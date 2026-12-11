// Package hookcfg manages RepoLens entries in Claude Code and Codex hook configs.
package hookcfg

import (
	"fmt"
	"regexp"
	"strings"
)

// Client identifies a hook config format.
type Client string

const (
	Claude Client = "claude"
	Codex  Client = "codex"
)

// Entry describes one command handler and its event matcher.
type Entry struct {
	Event, Matcher string
	Command        string
	Timeout        int
	Async          bool
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// Entries returns the RepoLens handlers supported by client.
func Entries(client Client, exe, dbPath string) []Entry {
	command := shellQuote(exe) + " ingest --client " + string(client)
	if dbPath != "" {
		command += " --db " + shellQuote(dbPath)
	}
	command += " || true"

	var entries []Entry
	switch client {
	case Claude:
		entries = []Entry{
			{Event: "SessionStart"}, {Event: "UserPromptSubmit"},
			{Event: "PostToolUse", Matcher: "*"}, {Event: "PostToolUseFailure", Matcher: "*"},
			{Event: "SubagentStart"}, {Event: "SubagentStop"}, {Event: "Stop"},
			{Event: "StopFailure"}, {Event: "SessionEnd"}, {Event: "Interrupt"},
		}
	case Codex:
		entries = []Entry{
			{Event: "SessionStart"}, {Event: "UserPromptSubmit"}, {Event: "PostToolUse"},
			{Event: "SubagentStart"}, {Event: "SubagentStop"}, {Event: "Stop"},
			{Event: "Interrupt"}, {Event: "SessionEnd"},
		}
	}
	for i := range entries {
		entry := &entries[i]
		entry.Command = command
		entry.Timeout = 5
		entry.Async = client == Claude && entry.Event != "Interrupt"
		if entry.Event == "Interrupt" || (client == Codex && entry.Event == "SessionEnd") {
			entry.Timeout = 2
		}
	}
	return entries
}

// commandForm is the command Entries generates: '<exe>' ingest --client
// <client> [--db '<path>'] || true, single-quoted as shellQuote does.
var commandForm = regexp.MustCompile(`^'((?:[^']|'\\'')+)' ingest --client (claude|codex)(?: --db '(?:[^']|'\\'')+')? \|\| true$`)

// ours reports whether command is a RepoLens handler for client: exactly
// the form Entries generates, running a binary named repolens (another
// path or --db is a stale install of ours). A user's wrapper that merely
// mentions repolens is not.
func ours(command string, client Client) bool {
	m := commandForm.FindStringSubmatch(command)
	if m == nil || m[2] != string(client) {
		return false
	}
	return Named(strings.ReplaceAll(m[1], `'\''`, "'"))
}

// Named reports whether exe is a binary named repolens (or repolens.exe),
// the only name whose hook entries count as RepoLens's own.
func Named(exe string) bool {
	base := exe[strings.LastIndexAny(exe, `/\`)+1:]
	return base == "repolens" || base == "repolens.exe"
}

// ownedCommand returns a handler object, its command and whether it is a
// RepoLens command handler.
func ownedCommand(value any, client Client) (*object, string, bool) {
	handler, ok := value.(*object)
	if !ok {
		return nil, "", false
	}
	command, _ := str(handler.get("command"))
	typ, _ := str(handler.get("type"))
	return handler, command, typ == "command" && ours(command, client)
}

func groupHandlers(value any) (*object, []any) {
	group, ok := value.(*object)
	if !ok {
		return nil, nil
	}
	handlers, _ := group.get("hooks").([]any)
	return group, handlers
}

func newGroup(entry Entry) (group, handler *object) {
	handler = &object{{key: "type", value: "command"}, {key: "command", value: entry.Command}, {key: "timeout", value: entry.Timeout}}
	if entry.Async {
		handler.set("async", true)
	}
	group = &object{}
	if entry.Matcher != "" {
		group.set("matcher", entry.Matcher)
	}
	group.set("hooks", []any{handler})
	return group, handler
}

// Merge appends missing entries and updates stale commands in their existing slots.
func Merge(existing []byte, client Client, entries []Entry) ([]byte, bool, error) {
	root, hooks, err := parse(existing)
	if err != nil {
		return nil, false, err
	}
	if hooks == nil && len(entries) > 0 {
		hooks = &object{}
		root.set("hooks", hooks)
	}
	// Reserve exact matches first so an entry cannot overwrite a handler that
	// already satisfies another requested entry.
	matched := make([]bool, len(entries))
	used := make(map[*object]bool)
	for i, entry := range entries {
		groups, err := eventGroups(hooks, entry.Event)
		if err != nil {
			return nil, false, err
		}
		if handler := findHandler(groups, client, entry, used, true); handler != nil {
			matched[i] = true
			used[handler] = true
		}
	}
	changed := false
	for i, entry := range entries {
		if matched[i] {
			continue
		}
		groups, _ := eventGroups(hooks, entry.Event)
		if handler := findHandler(groups, client, entry, used, false); handler != nil {
			handler.set("command", entry.Command)
			used[handler] = true
		} else {
			group, handler := newGroup(entry)
			used[handler] = true
			hooks.set(entry.Event, append(groups, group))
		}
		changed = true
	}
	return output(existing, root, changed)
}

func eventGroups(hooks *object, event string) ([]any, error) {
	i := hooks.index(event)
	if i < 0 {
		return nil, nil
	}
	groups, ok := (*hooks)[i].value.([]any)
	if !ok {
		return nil, fmt.Errorf("hooks event %q must be an array", event)
	}
	return groups, nil
}

func findHandler(groups []any, client Client, entry Entry, used map[*object]bool, exact bool) *object {
	for _, value := range groups {
		group, handlers := groupHandlers(value)
		if group == nil {
			continue
		}
		matcher, _ := str(group.get("matcher"))
		if matcher != entry.Matcher {
			continue
		}
		for _, value := range handlers {
			handler, command, owned := ownedCommand(value, client)
			if handler == nil || used[handler] {
				continue
			}
			if (exact && command == entry.Command) || (!exact && owned) {
				return handler
			}
		}
	}
	return nil
}

// Remove deletes RepoLens handlers and prunes containers emptied by their removal.
func Remove(existing []byte, client Client) ([]byte, bool, error) {
	root, hooks, err := parse(existing)
	if err != nil {
		return nil, false, err
	}
	if hooks == nil {
		return existing, false, nil
	}
	changed := false
	for i := len(*hooks) - 1; i >= 0; i-- {
		groups, ok := (*hooks)[i].value.([]any)
		if !ok {
			continue
		}
		keptGroups := groups[:0]
		for _, value := range groups {
			group, handlers := groupHandlers(value)
			keptHandlers := handlers[:0]
			for _, handler := range handlers {
				if _, _, owned := ownedCommand(handler, client); !owned {
					keptHandlers = append(keptHandlers, handler)
				}
			}
			if len(keptHandlers) != len(handlers) {
				changed = true
				if len(keptHandlers) == 0 {
					continue
				}
				group.set("hooks", keptHandlers)
			}
			keptGroups = append(keptGroups, value)
		}
		if len(keptGroups) != len(groups) {
			if len(keptGroups) == 0 {
				hooks.remove(i)
			} else {
				(*hooks)[i].value = keptGroups
			}
		}
	}
	if changed && len(*hooks) == 0 {
		root.remove(root.index("hooks"))
	}
	return output(existing, root, changed)
}

// EventStatus describes the first RepoLens command found for an event.
type EventStatus struct {
	Event   string
	Present bool
	Command string
}

// StatusReport lists supported events followed by any additional events with
// RepoLens handlers.
type StatusReport struct {
	Events []EventStatus
}

// Status reports the RepoLens handlers present in the config.
func Status(existing []byte, client Client) (StatusReport, error) {
	_, hooks, err := parse(existing)
	if err != nil {
		return StatusReport{}, err
	}
	var report StatusReport
	indices := make(map[string]int)
	for _, entry := range Entries(client, "", "") {
		indices[entry.Event] = len(report.Events)
		report.Events = append(report.Events, EventStatus{Event: entry.Event})
	}
	if hooks == nil {
		return report, nil
	}
	for _, field := range *hooks {
		groups, _ := field.value.([]any)
		command := firstOwnedCommand(groups, client)
		if command == "" {
			continue
		}
		status := EventStatus{Event: field.key, Present: true, Command: command}
		if i, ok := indices[field.key]; ok {
			report.Events[i] = status
		} else {
			report.Events = append(report.Events, status)
		}
	}
	return report, nil
}

func firstOwnedCommand(groups []any, client Client) string {
	for _, group := range groups {
		_, handlers := groupHandlers(group)
		for _, handler := range handlers {
			if _, command, owned := ownedCommand(handler, client); owned {
				return command
			}
		}
	}
	return ""
}
