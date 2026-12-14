// Package ldctx builds the LaunchDarkly evaluation context for a gateway request.
package ldctx

import (
	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
)

// Consumer is the authenticated Kong consumer (nil when the route has no auth).
type Consumer struct {
	ID       string
	Username string
	CustomID string
	Tags     []string
}

// Options mirror the plugin config fields that shape the context.
type Options struct {
	AgentKind string
	UserKind  string
	// UserKey is the value of the configured user header ("" if absent).
	UserKey string
	// AgentKeyFallback is used when there is no consumer ("" if absent).
	AgentKeyFallback string
	// AgentAttributes are header-derived attributes added to the agent context.
	AgentAttributes map[string]string
}

// AnonymousKey is the agent key used when neither a consumer nor a fallback
// header identifies the caller. It is marked anonymous so it does not create
// a context record in LaunchDarkly.
const AnonymousKey = "anonymous-gateway-caller"

// Build returns an agent context (from the consumer), multi-kinded with a user
// context when a user key is present.
func Build(c *Consumer, o Options) ldcontext.Context {
	agentKind := ldcontext.Kind(orDefault(o.AgentKind, "agent"))
	userKind := ldcontext.Kind(orDefault(o.UserKind, "user"))

	var ab *ldcontext.Builder
	switch {
	case c != nil && c.ID != "":
		ab = ldcontext.NewBuilder(c.ID).Kind(agentKind)
		if c.Username != "" {
			ab.Name(c.Username)
		}
		if c.CustomID != "" {
			ab.SetString("customId", c.CustomID)
		}
		if len(c.Tags) > 0 {
			arr := ldvalue.ArrayBuild()
			for _, t := range c.Tags {
				arr.Add(ldvalue.String(t))
			}
			ab.SetValue("tags", arr.Build())
		}
	case o.AgentKeyFallback != "":
		ab = ldcontext.NewBuilder(o.AgentKeyFallback).Kind(agentKind)
	default:
		ab = ldcontext.NewBuilder(AnonymousKey).Kind(agentKind).Anonymous(true)
	}
	for attr, v := range o.AgentAttributes {
		if v != "" {
			ab.TrySetValue(attr, ldvalue.String(v))
		}
	}
	agent := ab.Build()

	if o.UserKey == "" {
		return agent
	}
	user := ldcontext.NewBuilder(o.UserKey).Kind(userKind).Build()
	return ldcontext.NewMultiBuilder().Add(agent).Add(user).Build()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
