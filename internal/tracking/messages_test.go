package tracking

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseContent(t *testing.T) {
	req := `{"model":"m","messages":[
	  {"role":"system","content":"Be brief."},
	  {"role":"user","content":"Status of ORD-1?"},
	  {"role":"assistant","content":"Checking.","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_order","arguments":"{\"id\":\"ORD-1\"}"}}]},
	  {"role":"tool","tool_call_id":"call_1","content":"Shipped"},
	  {"role":"user","content":[{"type":"text","text":"And ORD-2?"}]}]}`
	resp := `{"id":"msg_1","choices":[{"index":0,"message":{"role":"assistant","content":"ORD-2 is processing."},"finish_reason":"stop"}]}`

	c := ParseContent(req, resp)
	if !reflect.DeepEqual(c.SystemInstructions, []Part{{Type: "text", Content: "Be brief."}}) {
		t.Errorf("system = %+v", c.SystemInstructions)
	}
	want := []Message{
		{Role: "user", Parts: []Part{{Type: "text", Content: "Status of ORD-1?"}}},
		{Role: "assistant", Parts: []Part{{Type: "text", Content: "Checking."}, {Type: "tool_call", ID: "call_1", Name: "get_order", Arguments: `{"id":"ORD-1"}`}}},
		{Role: "tool", Parts: []Part{{Type: "tool_call_response", ID: "call_1", Response: "Shipped"}}},
		{Role: "user", Parts: []Part{{Type: "text", Content: "And ORD-2?"}}},
	}
	if !reflect.DeepEqual(c.Input, want) {
		got, _ := json.Marshal(c.Input)
		t.Errorf("input = %s", got)
	}
	if len(c.Output) != 1 || c.Output[0].Parts[0].Content != "ORD-2 is processing." || c.Output[0].FinishReason != "stop" ||
		c.ResponseID != "msg_1" || !reflect.DeepEqual(c.FinishReasons, []string{"stop"}) {
		t.Errorf("output = %+v id=%q reasons=%v", c.Output, c.ResponseID, c.FinishReasons)
	}
	// Wire shape LaunchDarkly expects.
	b, _ := json.Marshal(c.Output)
	if string(b) != `[{"role":"assistant","parts":[{"type":"text","content":"ORD-2 is processing."}],"finish_reason":"stop"}]` {
		t.Errorf("output json = %s", b)
	}
}

func TestDeriveConversationIDIsStableAcrossTurns(t *testing.T) {
	turn1 := []byte(`{"messages":[{"role":"system","content":"s"},{"role":"user","content":"Hi"}]}`)
	turn2 := []byte(`{"messages":[{"role":"system","content":"s"},{"role":"user","content":"Hi"},{"role":"assistant","content":"Hello"},{"role":"user","content":"More"}]}`)
	a, b := DeriveConversationID("agent:c1", turn1), DeriveConversationID("agent:c1", turn2)
	if a == "" || a != b {
		t.Errorf("turns differ: %q vs %q", a, b)
	}
	if DeriveConversationID("agent:c2", turn1) == a {
		t.Error("different callers must not share a conversation")
	}
	if DeriveConversationID("agent:c1", []byte(`{"messages":[]}`)) != "" {
		t.Error("no user message should give no id")
	}
}
