package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// Claude Code hooks name the session's model only on an interactive
// SessionStart (docs/research/agent-hooks.md). At a Stop, ingest reads
// the model of the turn's last assistant message from the session
// transcript instead: only the tail, only that one field.

// maxTranscriptTail bounds the bytes of a transcript read for its model.
const maxTranscriptTail = 256 << 10

// ClaudeStopModel is the model of the last main-agent assistant message in
// the transcript a Claude hook payload names (transcript_path), read when
// the payload is a Stop; "" when it is not, or the model cannot be read.
func ClaudeStopModel(raw []byte) string {
	var p struct {
		Event          string `json:"hook_event_name"`
		TranscriptPath string `json:"transcript_path"`
		AgentID        string `json:"agent_id"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Event != "Stop" || p.AgentID != "" {
		return ""
	}
	return TranscriptModel(p.TranscriptPath)
}

// TranscriptModel reads at most the last maxTranscriptTail bytes of a
// Claude Code transcript (an absolute path to a regular .jsonl file) and
// returns the model of its last assistant message that is not a
// subagent's (isSidechain) and names a valid model ("<synthetic>", Claude
// Code's own messages, does not). Nothing else of the transcript is kept.
func TranscriptModel(path string) string {
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".jsonl" {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	off := max(fi.Size()-maxTranscriptTail, 0)
	buf := make([]byte, fi.Size()-off)
	n, err := f.ReadAt(buf, off)
	if err != nil && err != io.EOF {
		return ""
	}
	buf = buf[:n]
	if off > 0 { // the first line is cut: skip it
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return ""
		}
		buf = buf[i+1:]
	}
	for len(buf) > 0 {
		i := bytes.LastIndexByte(bytes.TrimRight(buf, "\n"), '\n')
		line := buf[i+1:]
		buf = buf[:max(i, 0)]
		if !bytes.Contains(line, []byte(`"assistant"`)) {
			continue
		}
		var m struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			Message     struct {
				Role  string `json:"role"`
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &m) != nil || m.Type != "assistant" || m.IsSidechain || m.Message.Role != "assistant" {
			continue
		}
		if name := ModelName(m.Message.Model); name != "" {
			return name
		}
	}
	return ""
}
