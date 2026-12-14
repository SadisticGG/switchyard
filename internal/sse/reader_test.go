package sse

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func readAll(t *testing.T, input string) []Event {
	t.Helper()
	r := NewReader(strings.NewReader(input))
	var events []Event
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			return events
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		events = append(events, ev)
	}
}

func TestReader(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []Event
	}{
		{
			name:  "openai style",
			input: "data: {\"a\":1}\n\ndata: [DONE]\n\n",
			want:  []Event{{Data: `{"a":1}`}, {Data: "[DONE]"}},
		},
		{
			name:  "named events and CRLF",
			input: "event: ping\r\ndata: {}\r\n\r\nevent: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n",
			want:  []Event{{Name: "ping", Data: "{}"}, {Name: "message_stop", Data: `{"type":"message_stop"}`}},
		},
		{
			name:  "comments, multi-line data, no space after colon",
			input: ": keep-alive\n\ndata:line1\ndata: line2\n\n",
			want:  []Event{{Data: "line1\nline2"}},
		},
		{
			name:  "event without data is dropped",
			input: "event: lonely\n\ndata: x\n\n",
			want:  []Event{{Data: "x"}},
		},
		{
			name:  "last event without trailing blank line",
			input: "data: tail",
			want:  []Event{{Data: "tail"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := readAll(t, tt.input); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
