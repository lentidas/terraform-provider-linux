package linux

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/stretchr/testify/require"
)

// The value that the SDK test helpers use for a value that is only known after apply.
const unknownValue = "74D93920-ED26-11E3-AC10-0800200C9A66"

const exampleHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleEx"

type managedResource struct {
	name   string
	res    *schema.Resource
	config map[string]interface{}
}

func managedResources() []managedResource {
	return []managedResource{
		{"linux_file", fileResource(), map[string]interface{}{"path": "/tmp/a", "content": "x"}},
		{"linux_directory", directoryResource(), map[string]interface{}{"path": "/tmp/d"}},
		{"linux_script", scriptResource(), map[string]interface{}{
			"lifecycle_commands": []interface{}{map[string]interface{}{"create": "true", "read": "true", "delete": "true"}},
		}},
	}
}

func overrideWith(settings map[string]interface{}) map[string]interface{} {
	override := map[string]interface{}{"id": "host", "host": "192.0.2.1"}
	for k, v := range settings {
		override[k] = v
	}
	return override
}

func planOf(t *testing.T, m managedResource, state *terraform.InstanceState, override map[string]interface{}) error {
	t.Helper()
	config := map[string]interface{}{}
	for k, v := range m.config {
		config[k] = v
	}
	if override != nil {
		config["provider_override"] = []interface{}{override}
	}
	_, err := m.res.Diff(context.Background(), state, terraform.NewResourceConfigRaw(config), &linuxPool{def: &linux{}})
	return err
}

// Without this check, a plan could destroy objects, which runs their commands on the host, and only then fail to connect
// when it creates their replacements.
func TestPlanRequiresAHostKeyOrTheFlag(t *testing.T) {
	for _, m := range managedResources() {
		t.Run(m.name, func(t *testing.T) {
			refused := map[string]map[string]interface{}{
				"neither":                 overrideWith(nil),
				"the flag turned off":     overrideWith(map[string]interface{}{"skip_host_key_verification": false}),
				"the flag and a key":      overrideWith(map[string]interface{}{"skip_host_key_verification": true, "host_key": exampleHostKey}),
				"the flag and a bastion":  overrideWith(map[string]interface{}{"skip_host_key_verification": true, "bastion_host_key": exampleHostKey}),
				"the flag and a bad bkey": overrideWith(map[string]interface{}{"skip_host_key_verification": true, "host_key": exampleHostKey, "bastion_host_key": unknownValue}),
			}
			for name, override := range refused {
				t.Run("refuses "+name, func(t *testing.T) {
					err := planOf(t, m, nil, override)
					require.ErrorContains(t, err, "provider_override")
					require.ErrorContains(t, err, "skip_host_key_verification")
				})
			}

			accepted := map[string]map[string]interface{}{
				"a host key":                      overrideWith(map[string]interface{}{"host_key": exampleHostKey}),
				"the flag":                        overrideWith(map[string]interface{}{"skip_host_key_verification": true}),
				"a key that is not known yet":     overrideWith(map[string]interface{}{"host_key": unknownValue}),
				"a flag that is not known yet":    overrideWith(map[string]interface{}{"skip_host_key_verification": unknownValue}),
				"a host that is not known yet":    overrideWith(map[string]interface{}{"host": unknownValue, "host_key": exampleHostKey}),
				"a bastion key that is not known": overrideWith(map[string]interface{}{"skip_host_key_verification": true, "bastion_host_key": unknownValue}),
			}
			for name, override := range accepted {
				t.Run("accepts "+name, func(t *testing.T) {
					require.NoError(t, planOf(t, m, nil, override))
				})
			}

			t.Run("accepts no override", func(t *testing.T) {
				require.NoError(t, planOf(t, m, nil, nil))
			})
		})
	}
}

// State from before keys were required is migrated with the flag set, so a configuration that does not say anything about
// the key must not pass for it.
func TestPlanRefusesAnExistingObjectWhoseConfigurationHasNoHostKey(t *testing.T) {
	for _, m := range managedResources() {
		t.Run(m.name, func(t *testing.T) {
			config := map[string]interface{}{}
			for k, v := range m.config {
				config[k] = v
			}
			config["provider_override"] = []interface{}{overrideWith(map[string]interface{}{"skip_host_key_verification": true})}
			rd := schema.TestResourceDataRaw(t, m.res.Schema, config)
			rd.SetId("managed")
			state := rd.State()

			require.NoError(t, planOf(t, m, state, overrideWith(map[string]interface{}{"skip_host_key_verification": true})))
			err := planOf(t, m, state, overrideWith(nil))
			require.ErrorContains(t, err, "skip_host_key_verification")
		})
	}
}
