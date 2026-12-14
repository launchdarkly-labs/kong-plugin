package ldclient

import (
	"testing"
	"time"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ld "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v7/ldfiledata"
)

// TestDevFlagsFile checks dev/flags.json parses and its targeting rule works,
// so the local docker-compose demo behaves as the README describes.
func TestDevFlagsFile(t *testing.T) {
	c, err := ld.MakeCustomClient("offline-dev", ld.Config{
		DataSource: ldfiledata.DataSource().FilePaths("../../dev/flags.json"),
		Events:     ldcomponents.NoEvents(),
	}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	variation := func(ctx ldcontext.Context) string {
		v, err := c.JSONVariation("gateway-llm", ctx, ldvalue.Null())
		if err != nil {
			t.Fatal(err)
		}
		return v.GetByKey("_ldMeta").GetByKey("variationKey").StringValue()
	}
	prm := ldcontext.NewBuilder("c1").Kind("agent").SetString("customId", "prm-agent-001").Build()
	other := ldcontext.NewBuilder("c2").Kind("agent").Build()
	if got := variation(prm); got != "claude-haiku-cheap" {
		t.Errorf("prm agent got %q", got)
	}
	if got := variation(other); got != "claude-sonnet-default" {
		t.Errorf("other agent got %q", got)
	}
}
