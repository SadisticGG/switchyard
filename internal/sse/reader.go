// Package sse implements a minimal Server-Sent Events reader.
package sse

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// Event is one dispatched SSE event.
type Event struct {
	Name string // value of the "event:" field, empty if absent
	Data string // "data:" lines joined with "\n"
}

// Reader reads events from an SSE stream.
type Reader struct {
	r *bufio.Reader
}

// NewReader returns a Reader reading from r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 64*1024)}
}

// Next returns the next event with data. It returns io.EOF at the end of the stream.
func (r *Reader) Next() (Event, error) {
	var (
		name string
		data []string
	)
	dispatch := func() Event { return Event{Name: name, Data: strings.Join(data, "\n")} }

	for {
		line, err := r.r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return Event{}, err
		}
		eof := err != nil
		line = strings.TrimRight(line, "\r\n")

		if line == "" {
			if data != nil {
				return dispatch(), nil
			}
			if eof {
				return Event{}, io.EOF
			}
			name = "" // an event without data is discarded
			continue
		}

		if !strings.HasPrefix(line, ":") { // lines starting with ':' are comments
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				name = value
			case "data":
				data = append(data, value)
			}
		}

		if eof {
			if data != nil {
				return dispatch(), nil
			}
			return Event{}, io.EOF
		}
	}
}
