package linux

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/stretchr/testify/require"
)

// legacyOverride is the provider_override block as 0.10.4 stored it: the host key settings were empty strings and
// skip_host_key_verification did not exist.
func legacyOverride(extra map[string]interface{}) map[string]interface{} {
	override := map[string]interface{}{
		"agent": false, "agent_identity": "", "bastion_certificate": "", "bastion_host": "", "bastion_host_key": "",
		"bastion_password": "", "bastion_port": float64(0), "bastion_private_key": "", "bastion_user": "",
		"certificate": "", "host": "192.0.2.1", "host_key": "", "id": "host", "password": "", "port": float64(22),
		"private_key": "", "script_path": "/tmp/linux-%RAND%.sh", "timeout": "5m", "user": "root",
	}
	for k, v := range extra {
		override[k] = v // a nil value is a null that the state can contain
	}
	return override
}

func upgradedOverride(t *testing.T, raw map[string]interface{}) map[string]interface{} {
	t.Helper()
	got, err := upgradeProviderOverrideV0(context.Background(), raw, nil)
	require.NoError(t, err)
	blocks, ok := got["provider_override"].([]interface{})
	require.True(t, ok)
	require.Len(t, blocks, 1)
	return blocks[0].(map[string]interface{})
}

func TestUpgradeSetsTheFlagOnlyWhereNoKeyWasRequired(t *testing.T) {
	const absent = "<absent>"
	tests := map[string]struct {
		extra map[string]interface{}
		want  interface{}
	}{
		"state of 0.10.4, which accepted any key":    {nil, true},
		"a flag that is null":                        {map[string]interface{}{"skip_host_key_verification": nil}, true},
		"a flag of false, which no key can verify":   {map[string]interface{}{"skip_host_key_verification": false}, true},
		"a flag that is already true":                {map[string]interface{}{"skip_host_key_verification": true}, true},
		"a host key that is null":                    {map[string]interface{}{"host_key": nil}, true},
		"a host key":                                 {map[string]interface{}{"host_key": exampleHostKey}, absent},
		"a host key and a flag of false":             {map[string]interface{}{"host_key": exampleHostKey, "skip_host_key_verification": false}, false},
		"only a bastion host key, which was checked": {map[string]interface{}{"bastion_host_key": exampleHostKey}, absent},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := upgradedOverride(t, map[string]interface{}{"provider_override": []interface{}{legacyOverride(tt.extra)}})

			if tt.want == absent {
				require.NotContains(t, got, "skip_host_key_verification")
				return
			}
			require.Equal(t, tt.want, got["skip_host_key_verification"])
		})
	}
}

func TestUpgradeLeavesOtherShapesAlone(t *testing.T) {
	for name, raw := range map[string]map[string]interface{}{
		"no block":                     {"id": "x"},
		"empty block":                  {"id": "x", "provider_override": []interface{}{}},
		"null block":                   {"id": "x", "provider_override": nil},
		"a block that is not a list":   {"id": "x", "provider_override": "unexpected"},
		"an element that is not a map": {"id": "x", "provider_override": []interface{}{"unexpected"}},
		"no state":                     nil,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := upgradeProviderOverrideV0(context.Background(), raw, nil)
			require.NoError(t, err)
			require.Equal(t, raw, got)
		})
	}
}

// The SDK refuses a resource whose upgraders do not form a chain up to its schema version, and decoding an old state
// needs the type of its schema.
func TestManagedResourcesUpgradeTheirState(t *testing.T) {
	require.NoError(t, Provider().InternalValidate())
	for _, m := range managedResources() {
		t.Run(m.name, func(t *testing.T) {
			require.Equal(t, 1, m.res.SchemaVersion)
			require.Len(t, m.res.StateUpgraders, 1)
			require.Equal(t, 0, m.res.StateUpgraders[0].Version)
			require.NotContains(t, m.res.StateUpgraders[0].Type.AttributeTypes(), "unexpected")
			block := m.res.StateUpgraders[0].Type.AttributeType("provider_override").ElementType()
			require.False(t, block.HasAttribute("skip_host_key_verification"), "the old schema has no such attribute")
			require.True(t, block.HasAttribute("host_key"))
		})
	}
}

// Defect: after the upgrade of 0.11.0, state written before keys were required could not connect, so refresh and delete
// failed with "the host key of ... is not set".
func TestUpgradedStateConnectsWithoutAHostKey(t *testing.T) {
	for _, m := range managedResources() {
		t.Run(m.name, func(t *testing.T) {
			raw := map[string]interface{}{"id": "managed", "provider_override": []interface{}{legacyOverride(nil)}}
			for k, v := range m.config {
				raw[k] = v
			}

			before := m.stateFrom(t, raw)
			require.ErrorContains(t, checkHostKey(getLinux(&linuxPool{def: &linux{}}, before).connInfo), "host key")

			upgraded, err := m.res.StateUpgraders[0].Upgrade(context.Background(), raw, nil)
			require.NoError(t, err)
			after := m.stateFrom(t, upgraded)
			require.NoError(t, checkHostKey(getLinux(&linuxPool{def: &linux{}}, after).connInfo))
		})
	}
}

func (m managedResource) stateFrom(t *testing.T, raw map[string]interface{}) *schema.ResourceData {
	t.Helper()
	// The resource data is built from the current schema, which is what the SDK does with an upgraded state.
	val, err := schema.JSONMapToStateValue(raw, m.res.CoreConfigSchema())
	require.NoError(t, err)
	state, err := m.res.ShimInstanceStateFromValue(val)
	require.NoError(t, err)
	return m.res.Data(state)
}
