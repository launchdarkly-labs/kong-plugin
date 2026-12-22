package plugin

import (
	"kong-plugin-launchdarkly-ai/internal/shadow"
	"kong-plugin-launchdarkly-ai/internal/tracking"
	"kong-plugin-launchdarkly-ai/internal/usage"
)

// log runs after the response has been sent: it never affects the client and
// only reports what Kong's AI analytics observed (and triggers sampled shadow
// runs in the background after a successful primary call).
func (c *Config) log(k kongAPI, d deps) {
	raw, err := k.Shared(SharedKey)
	if err != nil || raw == "" {
		return // Access did not evaluate a config for this request
	}
	st, err := tracking.Decode(raw)
	if err != nil {
		k.Warn("launchdarkly-ai-config: bad shared state: ", err.Error())
		return
	}
	// Always claim the pending shadow job so an error below never leaks it.
	var shadowJob shadow.Job
	var hasShadow bool
	if d.store != nil {
		shadowJob, hasShadow = d.store.Take(st.TrackData.RunID)
	}

	serialized, err := k.Serialize()
	if err != nil {
		k.Warn("launchdarkly-ai-config: could not serialize log entry: ", err.Error())
		return
	}
	u, err := usage.Parse(serialized)
	if err != nil {
		k.Warn("launchdarkly-ai-config: could not parse log entry: ", err.Error())
		return
	}
	if u.Provider != "" && st.TrackData.ProviderName == "" {
		st.TrackData.ProviderName = u.Provider
	}
	tracking.Report(d.sink, st, u)
	if d.span != nil {
		d.span(st, u)
	}
	// Shadow tests only run after a successful primary call.
	if hasShadow && d.shadows != nil && u.Status >= 200 && u.Status < 400 {
		d.shadows.Start(shadowJob, slogger())
	}
}
