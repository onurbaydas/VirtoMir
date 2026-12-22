package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestLogFormat(t *testing.T) {
	var b bytes.Buffer
	log, err := newLogger(&b, "json", slog.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hello", "addr", ":8420")
	var line map[string]any
	if err := json.Unmarshal(b.Bytes(), &line); err != nil || line["msg"] != "hello" || line["level"] != "INFO" || line["addr"] != ":8420" {
		t.Errorf("line = %s, err = %v", b.Bytes(), err)
	}
	if _, err := newLogger(&b, "xml", slog.LevelInfo); err == nil {
		t.Error("xml accepted")
	}
}
