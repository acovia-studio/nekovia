package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"
)

const logDirectory = "logs"

func openLogFile(directory string, now time.Time) (*os.File, error) {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, fmt.Errorf("create log directory %s: %w", directory, err)
	}

	date := now.Format("2006-01-02")
	for suffix := 0; ; suffix++ {
		name := date + ".log"
		if suffix > 0 {
			name = fmt.Sprintf("%s-%d.log", date, suffix)
		}

		path := filepath.Join(directory, name)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err == nil {
			return file, nil
		}

		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("create log file %s: %w", path, err)
		}
	}
}

type logOutput struct {
	file    io.Writer
	console io.Writer
}

func (output logOutput) Write(data []byte) (int, error) {
	fileWritten, fileErr := output.file.Write(data)
	consoleWritten, consoleErr := output.console.Write(data)

	if fileErr == nil && fileWritten != len(data) {
		fileErr = io.ErrShortWrite
	}
	if consoleErr == nil && consoleWritten != len(data) {
		consoleErr = io.ErrShortWrite
	}

	if err := errors.Join(fileErr, consoleErr); err != nil {
		return 0, err
	}

	return len(data), nil
}

func setupLogging() (func(), error) {
	file, err := openLogFile(logDirectory, time.Now())
	if err != nil {
		return nil, err
	}

	log.SetOutput(logOutput{file: file, console: os.Stderr})

	return func() {
		log.SetOutput(os.Stderr)
		_ = file.Close()
	}, nil
}
