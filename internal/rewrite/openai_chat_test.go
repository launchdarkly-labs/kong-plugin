package rewrite

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/launchdarkly/go-ai-sdk/aiserver"
)

func cfg() *aiserver.AiConfig {
	return &aiserver.AiConfig{
		Model: aiserver.Model{Name: "gpt-5.4", Parameters: map[string]any{"temperature": 0.2, "maxTokens": 512.0}},
		Messages: []aiserver.Message{
			{Role: "system", Text: "You are a claims assistant for {{team}}."},
		},
	}
}

func decodeMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestApply(t *testing.T) {
	in := []byte(`{"model":"client-model","temperature":0.9,"messages":[{"role":"system","content":"client sys"},{"role":"user","content":"hi"}],"stream":true,"seed":12345678901234567890}`)

	tests := []struct {
		name      string
		opts      Options
		wantModel string
		wantRoles []string
		wantTemp  float64
		wantFirst string
	}{
		{"prepend+override", Options{MessagesMode: MessagesPrepend, ParamsMode: ParamsOverride, OverrideModel: true, Variables: map[string]any{"team": "PRM"}},
			"gpt-5.4", []string{"system", "system", "user"}, 0.2, "You are a claims assistant for PRM."},
		{"replace drops client system", Options{MessagesMode: MessagesReplace, ParamsMode: ParamsOverride, OverrideModel: true},
			"gpt-5.4", []string{"system", "user"}, 0.2, "You are a claims assistant for {{team}}."}, // unknown vars are left as-is by aiserver.ParseTemplate,
		{"none + default_only + keep model", Options{MessagesMode: MessagesNone, ParamsMode: ParamsDefaultOnly, OverrideModel: false},
			"client-model", []string{"system", "user"}, 0.9, "client sys"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, res, err := Apply(in, cfg(), tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			m := decodeMap(t, out)
			if m["model"] != tt.wantModel || res.Model != tt.wantModel {
				t.Errorf("model = %v / %v, want %s", m["model"], res.Model, tt.wantModel)
			}
			var roles []string
			for _, msg := range m["messages"].([]any) {
				roles = append(roles, msg.(map[string]any)["role"].(string))
			}
			if !reflect.DeepEqual(roles, tt.wantRoles) {
				t.Errorf("roles = %v, want %v", roles, tt.wantRoles)
			}
			if got := m["messages"].([]any)[0].(map[string]any)["content"]; got != tt.wantFirst {
				t.Errorf("first content = %q, want %q", got, tt.wantFirst)
			}
			if m["temperature"] != tt.wantTemp {
				t.Errorf("temperature = %v, want %v", m["temperature"], tt.wantTemp)
			}
			if m["max_tokens"] != 512.0 {
				t.Errorf("max_tokens (from camelCase maxTokens) = %v", m["max_tokens"])
			}
			if m["stream"] != true {
				t.Error("stream flag lost")
			}
		})
	}
}

func TestApplyKeepsLargeNumbersExact(t *testing.T) {
	in := []byte(`{"messages":[{"role":"user","content":"x"}],"seed":12345678901234567890}`)
	out, _, err := Apply(in, cfg(), Options{MessagesMode: MessagesNone, OverrideModel: true})
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out) || !contains(string(out), `"seed":12345678901234567890`) {
		t.Errorf("seed not preserved: %s", out)
	}
}

func TestInstructionsBecomeSystemMessage(t *testing.T) {
	c := &aiserver.AiConfig{Instructions: "Be brief.", Model: aiserver.Model{Name: "m"}}
	out, res, err := Apply([]byte(`{"messages":[{"role":"user","content":"x"}]}`), c, Options{MessagesMode: MessagesPrepend, OverrideModel: true})
	if err != nil {
		t.Fatal(err)
	}
	first := decodeMap(t, out)["messages"].([]any)[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "Be brief." || res.MessagesInserted != 1 {
		t.Errorf("got %v (inserted %d)", first, res.MessagesInserted)
	}
}

func TestNotChat(t *testing.T) {
	for _, b := range []string{``, `[]`, `{"prompt":"x"}`, `not json`} {
		if IsChatRequest([]byte(b)) {
			t.Errorf("IsChatRequest(%q) = true", b)
		}
	}
}

func contains(s, sub string) bool { return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0) }
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
