package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/psfranchi/repolens/internal/model"
)

func TestLocalLLMCall(t *testing.T) {
	ollama := func(m string) model.LocalLLM { return model.LocalLLM{Provider: ProviderOllama, Model: m} }
	none := model.LocalLLM{}
	cases := []struct {
		cmd  string
		want model.LocalLLM
	}{
		// The CLI: run / chat / generate name a model.
		{`ollama run qwen3:8b "summarize the diff"`, ollama("qwen3:8b")},
		{`ollama run qwen3:32b`, ollama("qwen3:32b")},
		{`ollama chat llama3.2`, ollama("llama3.2")},
		{`ollama generate mistral "hi"`, ollama("mistral")},
		{`ollama run --verbose --format json qwen3:8b "x"`, ollama("qwen3:8b")},
		{`ollama run --keepalive=5m hf.co/bartowski/Llama-3.2-1B-Instruct-GGUF:Q4_K_M hi`, ollama("hf.co/bartowski/Llama-3.2-1B-Instruct-GGUF:Q4_K_M")},
		{`/usr/local/bin/ollama run phi4 "x"`, ollama("phi4")},
		{`ollama run "$MODEL" hi`, ollama("")},                // not a literal
		{`ollama run ` + strings.Repeat("m", 65), ollama("")}, // over 64 bytes
		{`ollama run`, ollama("")},
		// Wrappers, chains, shells the front-end unwraps.
		{`cd /tmp && timeout 60 ollama run qwen3:8b "x" | tee out.txt`, ollama("qwen3:8b")},
		{`bash -lc 'ollama run qwen3:8b "explain this"'`, ollama("qwen3:8b")},
		{`/usr/bin/zsh -lc "OLLAMA_HOST=127.0.0.1 nohup ollama run gemma3 x"`, ollama("gemma3")},
		{`echo hi | ollama run qwen3:8b`, ollama("qwen3:8b")},
		{`out=$(ollama run qwen3:8b "x"); echo "$out"`, ollama("qwen3:8b")},
		// Not model calls.
		{`ollama pull qwen3:8b`, none},
		{`ollama list`, none},
		{`ollama ps`, none},
		{`ollama serve`, none},
		{`ollama --version`, none},
		{`echo "ollama run qwen3:8b"`, none},
		{`grep -r "ollama run" docs/`, none},
		{`git commit -m "call ollama run x on 11434"`, none},
		{`cat <<'EOF'
ollama run qwen3:8b
EOF`, none},
		// HTTP to Ollama's local port.
		{`curl http://localhost:11434/api/chat -d '{"model":"qwen3:8b","messages":[{"role":"user","content":"hi"}]}'`, ollama("qwen3:8b")},
		{`curl -s -X POST http://127.0.0.1:11434/api/generate --data '{"model": "llama3.2", "prompt": "x"}'`, ollama("llama3.2")},
		{`curl -sS localhost:11434/api/embed --json '{"model":"nomic-embed-text","input":"x"}'`, ollama("nomic-embed-text")},
		{`curl http://[::1]:11434/api/embeddings -d "{\"model\":\"all-minilm\",\"prompt\":\"x\"}"`, ollama("all-minilm")},
		{`curl http://0.0.0.0:11434/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"qwen3:32b"}'`, ollama("qwen3:32b")},
		{`curl https://localhost:11434/v1/completions -d @body.json`, ollama("")},
		{`curl http://localhost:11434/api/chat -d "$BODY"`, ollama("")},
		{`curl -d '{"model":"qwen3:8b"}' 'http://localhost:11434/api/chat?stream=false'`, ollama("qwen3:8b")},
		{`wget -qO- --post-data='{"model":"phi4","prompt":"x"}' http://localhost:11434/api/generate`, ollama("phi4")},
		{`http POST :11434/api/chat model=qwen3:8b stream:=false`, ollama("qwen3:8b")},
		{`xh localhost:11434/api/generate model=llama3.2`, ollama("llama3.2")},
		{`curl -d '{"model":"bad name!"}' http://localhost:11434/api/chat`, ollama("")},
		// Other ports, hosts and paths are not.
		{`curl http://localhost:11434/api/tags`, none},
		{`curl http://localhost:11434/api/pull -d '{"model":"qwen3:8b"}'`, none},
		{`curl http://localhost:8080/api/chat -d '{"model":"qwen3:8b"}'`, none},
		{`curl https://ollama.example.com:11434/api/chat -d '{"model":"qwen3:8b"}'`, none},
		{`curl http://192.168.1.20:11434/api/generate -d '{"model":"qwen3:8b"}'`, none},
		{`curl http://localhost:114340/api/chat`, none},
		{`echo curl http://localhost:11434/api/chat`, none},
		{`go test ./...`, none},
		{``, none},
	}
	for _, c := range cases {
		if got := LocalLLMCall(c.cmd); got != c.want {
			t.Errorf("LocalLLMCall(%q) = %+v, want %+v", c.cmd, got, c.want)
		}
	}
}

func TestLocalLLMTool(t *testing.T) {
	cases := []struct {
		tool, model string
		want        model.LocalLLM
	}{
		{"mcp__ollama__chat", "qwen3:8b", model.LocalLLM{Provider: ProviderOllama, Model: "qwen3:8b"}},
		{"mcp__ollama-local__generate", "", model.LocalLLM{Provider: ProviderOllama}},
		{"mcp__My_Ollama__run", "x y", model.LocalLLM{Provider: ProviderOllama}},
		{"mcp__docs__search", "qwen3:8b", model.LocalLLM{}},
		{"mcp__docs__ollama_search", "", model.LocalLLM{}}, // the tool, not the server
		{"ollama", "", model.LocalLLM{}},
		{"Bash", "", model.LocalLLM{}},
		{"mcp__ollama", "", model.LocalLLM{}}, // no tool part
	}
	for _, c := range cases {
		if got := LocalLLMTool(c.tool, c.model); got != c.want {
			t.Errorf("LocalLLMTool(%q, %q) = %+v, want %+v", c.tool, c.model, got, c.want)
		}
	}
}

func TestModelName(t *testing.T) {
	cases := map[string]string{
		"claude-sonnet-4-5-20250929": "claude-sonnet-4-5-20250929",
		"claude-opus-4-6[1m]":        "claude-opus-4-6",
		" qwen3:32b ":                "qwen3:32b",
		"gpt-6.2-sol":                "gpt-6.2-sol",
		"<synthetic>":                "",
		"a b":                        "",
		"":                           "",
		strings.Repeat("x", 64):      strings.Repeat("x", 64),
		strings.Repeat("x", 65):      "",
		"qwen3:8b\n":                 "qwen3:8b",
		"mödel":                      "",
	}
	for in, want := range cases {
		if got := ModelName(in); got != want {
			t.Errorf("ModelName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Claude and Codex hook tool calls carry the tag; an Ollama MCP tool
// takes its model from tool_input.model.
func TestParseLocalLLM(t *testing.T) {
	recv := time.Unix(1000, 0)
	bash := `{"session_id":"s","cwd":"/work/repo","prompt_id":"p","hook_event_name":"PostToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"ollama run qwen3:8b \"review this\"","description":"Ask the local model"},"tool_use_id":"t1"}`
	if ev := ParseClaude([]byte(bash), recv, Options{}); ev.LocalLLM != (model.LocalLLM{Provider: "ollama", Model: "qwen3:8b"}) {
		t.Errorf("claude bash: %+v", ev.LocalLLM)
	}
	mcp := `{"session_id":"s","cwd":"/work/repo","prompt_id":"p","hook_event_name":"PostToolUse","tool_name":"mcp__ollama__chat",` +
		`"tool_input":{"model":"llama3.2","messages":[{"role":"user","content":"secret prompt"}]},"tool_response":{"message":"x"},"tool_use_id":"t2"}`
	ev := ParseClaude([]byte(mcp), recv, Options{})
	if ev.LocalLLM != (model.LocalLLM{Provider: "ollama", Model: "llama3.2"}) {
		t.Errorf("claude mcp: %+v", ev.LocalLLM)
	}
	if strings.Contains(ev.Summary, "secret") {
		t.Errorf("prompt leaked into summary %q", ev.Summary)
	}
	codex := `{"session_id":"s","turn_id":"t","cwd":"/work/repo","hook_event_name":"PostToolUse","model":"gpt-6.2-sol","tool_name":"Bash",` +
		`"tool_input":{"command":"curl -s localhost:11434/api/chat -d '{\"model\":\"qwen3:8b\"}'"},"tool_response":"","tool_use_id":"exec-1"}`
	if ev := ParseCodexHook([]byte(codex), recv, Options{}); ev.LocalLLM != (model.LocalLLM{Provider: "ollama", Model: "qwen3:8b"}) {
		t.Errorf("codex bash: %+v", ev.LocalLLM)
	}
	s := NewCodexExecStream("/work/repo", Options{})
	s.Line([]byte(`{"type":"thread.started","thread_id":"th"}`), recv)
	s.Line([]byte(`{"type":"turn.started"}`), recv)
	s.Line([]byte(`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"/usr/bin/zsh -lc 'ollama run gemma3 hi'","status":"in_progress"}}`), recv)
	evs := s.Line([]byte(`{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"/usr/bin/zsh -lc 'ollama run gemma3 hi'","exit_code":0,"status":"completed"}}`), recv)
	if len(evs) != 1 || evs[0].LocalLLM != (model.LocalLLM{Provider: "ollama", Model: "gemma3"}) {
		t.Errorf("codex exec: %+v", evs)
	}
}

// A spooled record with a local-model tag or model name no parser makes
// keeps the record and drops the field.
func TestValidRecordDegradesModels(t *testing.T) {
	cases := []struct {
		name  string
		local model.LocalLLM
		mdl   string
		want  model.LocalLLM
		wantM string
	}{
		{"valid", model.LocalLLM{Provider: "ollama", Model: "qwen3:8b"}, "claude-sonnet-4-5", model.LocalLLM{Provider: "ollama", Model: "qwen3:8b"}, "claude-sonnet-4-5"},
		{"unknown provider", model.LocalLLM{Provider: "lmstudio", Model: "x"}, "", model.LocalLLM{}, ""},
		{"model without provider", model.LocalLLM{Model: "x"}, "", model.LocalLLM{}, ""},
		{"bad local model", model.LocalLLM{Provider: "ollama", Model: "rm -rf /"}, "", model.LocalLLM{Provider: "ollama"}, ""},
		{"long local model", model.LocalLLM{Provider: "ollama", Model: strings.Repeat("q", 65)}, "", model.LocalLLM{Provider: "ollama"}, ""},
		{"bad session model", model.LocalLLM{}, "<synthetic>", model.LocalLLM{}, ""},
		{"control chars", model.LocalLLM{}, "gpt\x1b[31m", model.LocalLLM{}, ""},
	}
	for _, c := range cases {
		r := Record{Client: "claude", Event: Event{Provider: Claude, SessionID: "s", Kind: KindTool, LocalLLM: c.local, Model: c.mdl}}
		if !validRecord(&r) {
			t.Errorf("%s: record rejected", c.name)
			continue
		}
		if r.Event.LocalLLM != c.want || r.Event.Model != c.wantM {
			t.Errorf("%s: got %+v %q, want %+v %q", c.name, r.Event.LocalLLM, r.Event.Model, c.want, c.wantM)
		}
	}
}

// BenchmarkLocalLLMCall: the detector on commands that name no local
// model (the common case: a substring check) and on ones that do.
func BenchmarkLocalLLMCall(b *testing.B) {
	cmds := map[string]string{
		"plain":  `cd sub && go test ./... 2>&1 | tail -5 && git add -A && git commit -m "fix: x" && git push`,
		"ollama": `bash -lc 'ollama run qwen3:8b "summarize the diff"'`,
		"curl":   `curl -s http://localhost:11434/api/chat -d '{"model":"qwen3:8b","messages":[{"role":"user","content":"hi"}]}'`,
		"4KB":    strings.Repeat("git -C sub checkout notes.go; ", 140),
	}
	for name, cmd := range cmds {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				LocalLLMCall(cmd)
			}
		})
	}
}

// A local model call's summary is its shape and model only: the prompt or
// request body on the command line is never kept.
func TestLocalCallSummary(t *testing.T) {
	for cmd, want := range map[string]string{
		`ollama run qwen3:8b "SECRET prompt"`:                                          "ollama run qwen3:8b …",
		`cd /tmp && ollama chat "$M" "SECRET"`:                                         "ollama chat …",
		`bash -lc 'ollama generate gemma3 SECRET'`:                                     "ollama generate gemma3 …",
		`curl -s http://localhost:11434/api/chat -d '{"model":"llama3.2","SECRET":1}'`: "curl ollama /api/chat llama3.2 …",
		`wget --post-data='{"SECRET":1}' http://127.0.0.1:11434/v1/completions/`:       "wget ollama /v1/completions …",
		`http :11434/api/embed model=nomic-embed-text input=SECRET`:                    "http ollama /api/embed nomic-embed-text …",
	} {
		_, got := localCall(cmd)
		if got != want {
			t.Errorf("localCall(%q) summary %q, want %q", cmd, got, want)
		}
	}
	recv := time.Unix(1000, 0)
	codex := `{"session_id":"s","turn_id":"t","cwd":"/work/repo","hook_event_name":"PostToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"ollama run qwen3:8b \"SECRET prompt\""},"tool_response":"","tool_use_id":"exec-1"}`
	if ev := ParseCodexHook([]byte(codex), recv, Options{Text: true}); ev.Summary != "ollama run qwen3:8b …" {
		t.Errorf("codex summary %q", ev.Summary)
	}
	claude := `{"session_id":"s","cwd":"/work/repo","prompt_id":"p","hook_event_name":"PostToolUseFailure","tool_name":"Bash",` +
		`"tool_input":{"command":"curl localhost:11434/api/generate -d '{\"prompt\":\"SECRET\"}'"},"tool_use_id":"t1","error":"Exit code 7"}`
	if ev := ParseClaude([]byte(claude), recv, Options{}); ev.Summary != "curl ollama /api/generate …" || ev.Status != StatusFailed {
		t.Errorf("claude failed call: summary %q status %s", ev.Summary, ev.Status)
	}
}
