package linux

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/spf13/cast"
)

// checkProviderOverrideHostKey refuses a plan whose provider_override cannot verify the host, as checkHostKey does when
// connecting. Without it, the connection would only fail during the apply, after objects that must be replaced were
// already destroyed on the host. A value that is only known after apply decides nothing, so it is left to the connection.
func checkProviderOverrideHostKey(_ context.Context, rd *schema.ResourceDiff, _ interface{}) error {
	block := attrScriptProviderOverride
	if !rd.NewValueKnown(block) {
		return nil
	}
	override := cast.ToSlice(rd.Get(block))
	if len(override) == 0 {
		return nil
	}
	known := func(attr string) bool { return rd.NewValueKnown(block + ".0." + attr) }

	connInfo := cast.ToStringMapString(override[0])
	if !known(attrProviderSkipHostKeyVerification) {
		return nil
	}
	if !cast.ToBool(connInfo[attrProviderSkipHostKeyVerification]) && !known(attrProviderHostKey) {
		return nil
	}
	// An unknown value reads as empty, which only matters to the checks that need a value to be set.
	if err := checkHostKey(connInfo); err != nil {
		return fmt.Errorf("%s: %w", block, err)
	}
	return nil
}
