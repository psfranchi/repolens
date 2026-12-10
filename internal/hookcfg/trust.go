package hookcfg

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Codex records the user's trust in each hook under a key naming the
// config file, the event in snake case and the handler's position:
// "<file>:<event>:<group index>:<handler index>" (seen in Codex 0.175's
// config.toml as [hooks.state."…"] tables). Moving or changing an entry
// needs a new trust review.

// CodexTrustKeys lists the trust keys of the RepoLens handlers for client
// in the hook config read from file.
func CodexTrustKeys(file string, existing []byte, client Client) ([]string, error) {
	_, hooks, err := parse(existing)
	if err != nil || hooks == nil {
		return nil, err
	}
	var keys []string
	for _, field := range *hooks {
		groups, _ := field.value.([]any)
		for gi, group := range groups {
			_, handlers := groupHandlers(group)
			for hi, handler := range handlers {
				if _, _, owned := ownedCommand(handler, client); owned {
					keys = append(keys, file+":"+snake(field.key)+":"+strconv.Itoa(gi)+":"+strconv.Itoa(hi))
				}
			}
		}
	}
	return keys, nil
}

// snake turns an event name (PostToolUse) into its trust-key form
// (post_tool_use).
func snake(event string) string {
	var b strings.Builder
	for i, r := range event {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// RemoveShifts lists, as "<trust key> -> <group>:<handler>", the other
// handlers whose position Remove would change in the hook config read from
// file: Codex then needs them trusted again (/hooks).
func RemoveShifts(file string, existing []byte, client Client) ([]string, error) {
	_, hooks, err := parse(existing)
	if err != nil || hooks == nil {
		return nil, err
	}
	var shifts []string
	for _, field := range *hooks {
		groups, _ := field.value.([]any)
		removedGroups := 0
		for gi, group := range groups {
			_, handlers := groupHandlers(group)
			owned := 0
			for _, handler := range handlers {
				if _, _, ok := ownedCommand(handler, client); ok {
					owned++
				}
			}
			if len(handlers) > 0 && owned == len(handlers) {
				removedGroups++ // Remove drops the emptied group
				continue
			}
			ownedBefore := 0
			for hi, handler := range handlers {
				if _, _, ok := ownedCommand(handler, client); ok {
					ownedBefore++
					continue
				}
				if removedGroups > 0 || ownedBefore > 0 {
					shifts = append(shifts, fmt.Sprintf("%s:%s:%d:%d -> %d:%d", file, snake(field.key), gi, hi, gi-removedGroups, hi-ownedBefore))
				}
			}
		}
	}
	return shifts, nil
}
