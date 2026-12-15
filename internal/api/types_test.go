package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseChatRequest(t *testing.T) {
	req, err := ParseChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":"END","tools":[{"type":"function"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Stop) != 1 || req.Stop[0] != "END" {
		t.Errorf("stop = %v", req.Stop)
	}

	for _, body := range []string{`{`, `{"messages":[{"role":"user"}]}`, `{"model":"m","messages":[]}`} {
		if _, err := ParseChatRequest([]byte(body)); err == nil {
			t.Errorf("ParseChatRequest(%s): expected error", body)
		}
	}
}

func TestRawWithModelKeepsUnknownFields(t *testing.T) {
	req, err := ParseChatRequest([]byte(`{"model":"alias","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := req.UpstreamBody("gpt-x", true) // not streaming: include_usage must not be added
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "gpt-x" {
		t.Errorf("model = %v", got["model"])
	}
	if _, ok := got["tools"]; !ok {
		t.Error("tools field was dropped")
	}
	if _, ok := got["stream_options"]; ok {
		t.Error("stream_options added to a non-streaming request")
	}
}

func TestUpstreamBodyForcesStreamUsage(t *testing.T) {
	req, err := ParseChatRequest([]byte(`{"model":"a","stream":true,"stream_options":{"foo":1},"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.WantsUsage() {
		t.Error("client did not ask for usage")
	}
	raw, err := req.UpstreamBody("m", true)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		StreamOptions map[string]any `json:"stream_options"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.StreamOptions["include_usage"] != true || got.StreamOptions["foo"] != float64(1) {
		t.Errorf("stream_options = %v", got.StreamOptions)
	}
}

func TestMessageText(t *testing.T) {
	tests := []struct {
		content string
		want    string
		wantErr string
	}{
		{`"plain"`, "plain", ""},
		{`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`, "ab", ""},
		{`null`, "", ""},
		{`[{"type":"image_url","image_url":{"url":"x"}}]`, "", "image_url"},
		{`42`, "", "string or an array"},
	}
	for _, tt := range tests {
		got, err := Message{Content: json.RawMessage(tt.content)}.Text()
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Text(%s) err = %v, want %q", tt.content, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("Text(%s) = %q, %v; want %q", tt.content, got, err, tt.want)
		}
	}
}
