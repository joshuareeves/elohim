package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

// maximumLineSize is how much readLine takes, far more than a master key.
const maximumLineSize = 1024

// readLine returns the first line of input that isn't empty, up to its end or that of input. It
// calls prompt before each line. An empty one can come with a key that is pasted. It returns ctx's
// error soon after ctx has ended, also while nothing comes, io.EOF if input has nothing, and an error
// for a line that is longer than maximumLineSize. None repeats the line.
func readLine(ctx context.Context, input *os.File, prompt func()) ([]byte, error) {
	for {
		prompt()
		line, readError := readOneLine(ctx, input)
		if len(bytes.TrimSpace(line)) > 0 && (readError == nil || errors.Is(readError, io.EOF)) {
			return line, nil
		}
		if readError != nil {
			return nil, readError
		}
	}
}

// readOneLine returns the next line of input. It returns io.EOF with what came before the end of
// input.
func readOneLine(ctx context.Context, input *os.File) ([]byte, error) {
	var line []byte
	character := make([]byte, 1) // not more, since what follows the line isn't for this program
	for len(line) < maximumLineSize {
		// Nothing can end a read that waits, so it only begins once there is something.
		if waitError := waitForInput(ctx, input); waitError != nil {
			return nil, waitError
		}
		readSize, readError := input.Read(character)
		if readSize > 0 {
			if character[0] == '\n' {
				return line, nil
			}
			line = append(line, character[0])
		}
		if readError != nil {
			return line, readError
		}
	}
	return nil, fmt.Errorf("a line is longer than %d characters", maximumLineSize)
}
