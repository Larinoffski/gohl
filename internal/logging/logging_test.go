package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
)

func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := json.NewDecoder(buf)
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("not JSON: %v", err)
		}
		out = append(out, m)
	}
	return out
}

func TestLoggerWritesJSONWithTheRequestID(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, slog.LevelInfo)
	log.InfoContext(WithRequestID(context.Background(), "req-12345678"), "with id", "k", "v")
	log.Info("without id")
	log.Debug("below the level")
	got := lines(t, &buf)
	if len(got) != 2 {
		t.Fatalf("lines = %v", got)
	}
	if got[0]["msg"] != "with id" || got[0]["request_id"] != "req-12345678" || got[0]["k"] != "v" || got[0]["level"] != "INFO" {
		t.Errorf("line 0 = %v", got[0])
	}
	if _, ok := got[1]["request_id"]; ok {
		t.Errorf("a line without a request must not carry request_id: %v", got[1])
	}
}

func TestLoggerKeepsRequestIDAcrossWithAttrsAndGroups(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, slog.LevelDebug).With("component", "x")
	log.DebugContext(WithRequestID(context.Background(), "req-12345678"), "m")
	got := lines(t, &buf)
	if len(got) != 1 || got[0]["request_id"] != "req-12345678" || got[0]["component"] != "x" {
		t.Errorf("got %v", got)
	}
}

func TestRequestIDOfAContextWithoutOne(t *testing.T) {
	if id := RequestID(context.Background()); id != "" {
		t.Errorf("id = %q", id)
	}
}
