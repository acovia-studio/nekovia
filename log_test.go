package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestLogOutputWritesBothSides(t *testing.T) {
	var file bytes.Buffer
	output := logOutput{file: &file, console: failingWriter{}}

	if _, err := output.Write([]byte("line")); err == nil {
		t.Fatal("expected the console error")
	}

	if file.String() != "line" {
		t.Fatalf("file got %q", file.String())
	}
}

func TestOpenLogFileAddsCollisionSuffix(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "logs")
	now := time.Date(2026, 1, 6, 12, 0, 0, 0, time.UTC)

	wantNames := []string{
		"2026-01-06.log",
		"2026-01-06-1.log",
		"2026-01-06-2.log",
	}

	for _, want := range wantNames {
		file, err := openLogFile(directory, now)
		if err != nil {
			t.Fatal(err)
		}

		if got := filepath.Base(file.Name()); got != want {
			file.Close()
			t.Fatalf("got %q, want %q", got, want)
		}

		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
