package ldctx

import (
	"testing"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
)

func TestConsumerPlusUserIsMultiContext(t *testing.T) {
	c := Build(&Consumer{ID: "c-1", Username: "prm-agent", CustomID: "app-42", Tags: []string{"prod"}},
		Options{UserKey: "u-9", AgentAttributes: map[string]string{"team": "claims"}})
	if !c.Multiple() || c.Err() != nil {
		t.Fatalf("want valid multi-context, got %v (err %v)", c, c.Err())
	}
	agent := c.IndividualContextByKind("agent")
	if agent.Key() != "c-1" || agent.Name().StringValue() != "prm-agent" ||
		agent.GetValue("customId").StringValue() != "app-42" || agent.GetValue("team").StringValue() != "claims" {
		t.Errorf("agent = %v", agent)
	}
	if c.IndividualContextByKind("user").Key() != "u-9" {
		t.Error("user context missing")
	}
}

func TestFallbacks(t *testing.T) {
	c := Build(nil, Options{AgentKeyFallback: "hdr-agent", AgentKind: "service"})
	if c.Multiple() || c.Kind() != ldcontext.Kind("service") || c.Key() != "hdr-agent" {
		t.Errorf("fallback header: %v", c)
	}
	a := Build(nil, Options{})
	if a.Key() != AnonymousKey || !a.Anonymous() || a.Err() != nil {
		t.Errorf("anonymous: %v", a)
	}
}
