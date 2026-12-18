package linux

import (
	"context"
	"fmt"
	"maps"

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

// upgradeProviderOverrideV0 upgrades a state of the 0.10 versions and earlier, which accepted any host key. The stored
// provider_override is what refresh and delete connect with, and it cannot be changed from the configuration, so a block
// without a key keeps accepting any key: it gets the setting that says so. A block that has a key stays as it is. A
// block that only has a bastion host key stays as it is too, since the setting cannot be combined with it and the
// bastion host was verified; such an object needs a host key before it can connect.
func upgradeProviderOverrideV0(_ context.Context, rawState map[string]interface{}, _ interface{}) (map[string]interface{}, error) {
	blocks, _ := rawState[attrScriptProviderOverride].([]interface{})
	for _, block := range blocks {
		override, ok := block.(map[string]interface{})
		if !ok {
			continue
		}
		if isUnset(override[attrProviderHostKey]) && isUnset(override[attrProviderBastionHostKey]) {
			override[attrProviderSkipHostKeyVerification] = true
		}
	}
	return rawState, nil
}

func isUnset(v interface{}) bool {
	s, isString := v.(string)
	return v == nil || (isString && s == "")
}

// stateUpgradersV0 upgrades the state of a resource with the schema of before the skip_host_key_verification setting.
func stateUpgradersV0(resourceSchema map[string]*schema.Schema) []schema.StateUpgrader {
	oldOverride := maps.Clone(subSchemaProviderOverride)
	delete(oldOverride, attrProviderSkipHostKeyVerification)

	old := maps.Clone(resourceSchema)
	block := *resourceSchema[attrScriptProviderOverride]
	block.Elem = &schema.Resource{Schema: oldOverride}
	old[attrScriptProviderOverride] = &block

	return []schema.StateUpgrader{{
		Version: 0,
		Type:    (&schema.Resource{Schema: old}).CoreConfigSchema().ImpliedType(),
		Upgrade: upgradeProviderOverrideV0,
	}}
}
