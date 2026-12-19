package agent

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/psfranchi/repolens/internal/model"
)

// Local model calls a tool made, read from the raw command (like GitOps)
// or the tool name: an `ollama run|chat|generate <model>`, an HTTP request
// to Ollama's port on this machine, or a tool of an MCP server named for
// Ollama. Only the provider (a fixed vocabulary) and a literal model name
// are kept: never the prompt, the request body or the URL.

// ProviderOllama is the local model provider RepoLens recognizes.
const ProviderOllama = "ollama"

// maxModelName bounds a stored model name.
const maxModelName = 64

// ValidModelName reports a model name RepoLens stores: 1 to 64 bytes of
// [A-Za-z0-9._:/-].
func ValidModelName(s string) bool {
	if s == "" || len(s) > maxModelName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._:/-", c) >= 0) {
			return false
		}
	}
	return true
}

// ModelName is s as a stored model name: trimmed, a trailing context
// marker cut ("claude-opus-4-6[1m]"), empty unless ValidModelName.
func ModelName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '['); i > 0 && strings.HasSuffix(s, "]") {
		s = s[:i]
	}
	if !ValidModelName(s) {
		return ""
	}
	return s
}

// rawModel is a payload's model field as a ModelName: "" when it is not
// a string (a payload with an odd model field stays readable).
func rawModel(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return ModelName(s)
}

// ValidLocalLLM reports a local model call a parser can produce (or none).
func ValidLocalLLM(l model.LocalLLM) bool {
	if l == (model.LocalLLM{}) {
		return true
	}
	return l.Provider == ProviderOllama && (l.Model == "" || ValidModelName(l.Model))
}

// degradeLocalLLM drops what a parser cannot produce: an unknown provider
// drops the call, an invalid model name only the name.
func degradeLocalLLM(l model.LocalLLM) model.LocalLLM {
	if l.Provider != ProviderOllama {
		return model.LocalLLM{}
	}
	if l.Model != "" && !ValidModelName(l.Model) {
		l.Model = ""
	}
	return l
}

// LocalLLMTool tags a call of an MCP tool whose server is named for
// Ollama (`mcp__<server>__<tool>`, the server containing "ollama", any
// case); mdl is the tool input's model, kept when valid.
func LocalLLMTool(tool, mdl string) model.LocalLLM {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return model.LocalLLM{}
	}
	server, name, ok := strings.Cut(rest, "__")
	if !ok || name == "" || !strings.Contains(strings.ToLower(server), ProviderOllama) {
		return model.LocalLLM{}
	}
	return model.LocalLLM{Provider: ProviderOllama, Model: ModelName(mdl)}
}

// LocalLLMCall reads the first local model call of a shell command (the
// commands walkShell yields: chains, pipes, wrappers, `bash -c` payloads,
// substitutions; heredoc bodies and arguments of other commands, such as
// `echo "ollama run x"`, are not commands). Zero when it makes none. A
// command naming neither "ollama" nor Ollama's port is not parsed.
func LocalLLMCall(cmd string) model.LocalLLM {
	l, _ := localCall(cmd)
	return l
}

// localCall is LocalLLMCall and the summary that replaces the command's
// own: the call's shape from fixed words and the model name ("ollama run
// qwen3:8b …", "curl ollama /api/chat …"), so the prompt or request body
// on the command line is never kept. "" with no call.
func localCall(cmd string) (model.LocalLLM, string) {
	if !strings.Contains(cmd, ProviderOllama) && !strings.Contains(cmd, ollamaPort) {
		return model.LocalLLM{}, ""
	}
	var found model.LocalLLM
	var summary string
	walkShell(cmd, "", func(c shellCmd) {
		if found.Provider != "" {
			return
		}
		switch base := filepath.Base(c.words[0]); {
		case base == "ollama":
			if verb, m, ok := ollamaCLI(c.words[1:]); ok {
				found = model.LocalLLM{Provider: ProviderOllama, Model: m}
				summary = strings.Join(strings.Fields("ollama "+verb+" "+m), " ") + " …"
			}
		case httpClients[base]:
			if path, m, ok := ollamaHTTP(base, c.words[1:]); ok {
				found = model.LocalLLM{Provider: ProviderOllama, Model: m}
				summary = strings.Join(strings.Fields(base+" ollama "+path+" "+m), " ") + " …"
			}
		}
	})
	return found, summary
}

// localShell tags ev with the local model call of its shell command cmd,
// whose summary it replaces (see localCall): the prompt or request body a
// command line carries is never kept.
func localShell(ev *Event, cmd string) {
	if l, summary := localCall(cmd); l.Provider != "" {
		ev.LocalLLM, ev.Summary = l, summary
	}
}

// ollamaVerbs are the ollama subcommands that call a model (pull, list,
// ps, serve … do not).
var ollamaVerbs = map[string]bool{"run": true, "chat": true, "generate": true}

// ollamaValued are `ollama run` options whose value may be the next word.
var ollamaValued = optSet("--format", "--keepalive", "--dimensions")

// ollamaCLI reads `ollama <verb> [options] <model> …` arguments: ok when
// the verb calls a model; the verb, and the model name when it is a valid
// literal.
func ollamaCLI(args []string) (verbName, mdl string, ok bool) {
	verb := -1
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			verb = i
			break
		}
	}
	if verb < 0 || !ollamaVerbs[args[verb]] {
		return "", "", false
	}
	for i := verb + 1; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if ollamaValued[a] {
				i++
			}
			continue
		}
		return args[verb], ModelName(a), true
	}
	return args[verb], "", true
}

// httpClients are the commands whose requests are read: curl, wget and
// HTTPie / xh.
var httpClients = map[string]bool{"curl": true, "wget": true, "http": true, "https": true, "xh": true, "xhs": true}

// ollamaPort is Ollama's default port.
const ollamaPort = "11434"

// ollamaPaths are the API paths that call a model.
var ollamaPaths = map[string]bool{"/api/generate": true, "/api/chat": true, "/api/embed": true, "/api/embeddings": true,
	"/v1/chat/completions": true, "/v1/completions": true}

// loopbackHosts name this machine.
var loopbackHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "[::1]": true, "0.0.0.0": true}

// jsonModel finds a literal "model": "<name>" in a request body.
var jsonModel = regexp.MustCompile(`"model"\s*:\s*"([^"\\]*)"`)

// ollamaHTTP reads an HTTP client's arguments: ok when one is a URL of a
// model call on Ollama's local port; its API path (from ollamaPaths), and
// the model from the first literal "model" in a JSON body argument (or
// HTTPie's model=<name> item).
func ollamaHTTP(client string, args []string) (path, mdl string, ok bool) {
	for _, a := range args {
		if p, is := localOllamaURL(a); is {
			path, ok = p, true
			break
		}
	}
	if !ok {
		return "", "", false
	}
	for _, a := range args {
		if m := jsonModel.FindStringSubmatch(a); m != nil {
			return path, ModelName(m[1]), true
		}
		if client != "curl" && client != "wget" {
			if v, found := strings.CutPrefix(a, "model="); found {
				return path, ModelName(v), true
			}
		}
	}
	return path, "", true
}

// localOllamaURL reports a URL (scheme optional; HTTPie's ":11434/…" is
// localhost) of a model call on Ollama's port on this machine, and its
// API path (one of ollamaPaths).
func localOllamaURL(w string) (string, bool) {
	if !strings.Contains(w, ollamaPort) {
		return "", false
	}
	lower := strings.ToLower(w)
	for _, scheme := range []string{"http://", "https://"} {
		if strings.HasPrefix(lower, scheme) {
			w = w[len(scheme):]
			break
		}
	}
	hostPort, path, ok := strings.Cut(w, "/")
	if !ok {
		return "", false
	}
	path = "/" + path
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	i := strings.LastIndexByte(hostPort, ':')
	if i < 0 || hostPort[i+1:] != ollamaPort {
		return "", false
	}
	host := strings.ToLower(hostPort[:i])
	path = strings.TrimSuffix(path, "/")
	if host != "" && !loopbackHosts[host] || !ollamaPaths[path] {
		return "", false
	}
	return path, true
}
