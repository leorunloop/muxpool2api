package protocol

import (
	"encoding/json"
	"testing"
)

func TestStreamResponsesErrorEmitsFailedEvent(t *testing.T) {
	state := &ResponsesStreamState{Model: "test-model"}
	events := StreamResponsesError(state, "upstream interrupted", "upstream_stream_error")
	if len(events) < 3 {
		t.Fatalf("expected at least 3 events (created, in_progress, failed), got %d", len(events))
	}
	last := events[len(events)-1]
	if last.Event != "response.failed" {
		t.Fatalf("expected last event response.failed, got %q", last.Event)
	}
	var payload map[string]any
	if err := json.Unmarshal(last.Data, &payload); err != nil {
		t.Fatalf("unmarshal response.failed payload: %v", err)
	}
	respObj, _ := payload["response"].(map[string]any)
	if respObj["status"] != "failed" {
		t.Fatalf("expected response.status=failed, got %v", respObj["status"])
	}
	errObj, _ := respObj["error"].(map[string]any)
	if errObj["code"] != "upstream_stream_error" || errObj["message"] != "upstream interrupted" {
		t.Fatalf("unexpected error object: %#v", errObj)
	}
	if again := StreamResponsesError(state, "again", "code"); len(again) != 0 {
		t.Fatalf("expected idempotent second call to return no events, got %d", len(again))
	}
}

func TestStreamMessagesErrorEmitsErrorEvent(t *testing.T) {
	state := &MessagesStreamState{Model: "claude-test"}
	events := StreamMessagesError(state, "upstream interrupted")
	if len(events) != 1 {
		t.Fatalf("expected 1 error event, got %d", len(events))
	}
	if events[0].Event != "error" {
		t.Fatalf("expected event error, got %q", events[0].Event)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[0].Data, &payload); err != nil {
		t.Fatalf("unmarshal error payload: %v", err)
	}
	if payload["type"] != "error" {
		t.Fatalf("expected type=error, got %v", payload["type"])
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["message"] != "upstream interrupted" {
		t.Fatalf("unexpected error message: %#v", errObj)
	}
	if !state.Finished {
		t.Fatalf("expected state.Finished == true")
	}
	doneEvents, err := StreamMessagesDone(state)
	if err != nil {
		t.Fatalf("StreamMessagesDone returned err: %v", err)
	}
	if len(doneEvents) != 0 {
		t.Fatalf("expected no done events after StreamMessagesError, got %d", len(doneEvents))
	}
}
