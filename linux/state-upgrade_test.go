package linux

import (
	"regexp"
	"testing"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/acctest"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/stretchr/testify/require"
)

// State that 0.10.4 wrote, with a provider_override that has no host key, must keep working with this version: the
// refresh and the destroy of the replaced script connect with the stored block, which could not verify a host.
func TestAccLinuxStateOfAnEarlierVersionIsUpgraded(t *testing.T) {
	// The state refers to the provider as lentidas/linux, so the provider under test has to be registered under that name.
	t.Setenv("TF_ACC_PROVIDER_NAMESPACE", "lentidas")

	path := `"/tmp/linux/` + acctest.RandString(16) + `"`
	withoutHostKey := func(content string, flag bool) tfConf {
		override := testAccProvider.Copy().With("id", `"upgraded"`).Without("skip_host_key_verification")
		if flag {
			override.With("skip_host_key_verification", `true`)
		}
		return tfConf{
			Provider:         testAccOverridenProvider.Copy().Without("skip_host_key_verification"),
			ProviderOverride: override,
			File:             tfmap{"path": path, "content": content},
		}
	}

	resource.Test(t, resource.TestCase{
		PreCheck: testAccPreCheckConnection(t),
		Steps: []resource.TestStep{
			{
				ExternalProviders: map[string]resource.ExternalProvider{
					"linux": {Source: "lentidas/linux", VersionConstraint: "0.10.4"},
				},
				Config: testAccLinuxStateUpgradeConfig(t, withoutHostKey(`"one"`, false), false),
			},
			{
				ProviderFactories: testAccProviderFactories(),
				Config:            testAccLinuxStateUpgradeConfig(t, withoutHostKey(`"two"`, true), true),
				Check:             resource.TestCheckResourceAttr("linux_script.dependent", "output", "ok"),
			},
			{
				ProviderFactories: testAccProviderFactories(),
				Config:            testAccLinuxStateUpgradeConfig(t, withoutHostKey(`"two"`, false), true),
				PlanOnly:          true,
				ExpectError:       regexp.MustCompile(`skip_host_key_verification`),
			},
		},
	})
}

func testAccProviderFactories() map[string]func() (*schema.Provider, error) {
	return map[string]func() (*schema.Provider, error){
		"linux": func() (*schema.Provider, error) { return Provider(), nil },
	}
}

func testAccLinuxStateUpgradeConfig(t *testing.T, conf tfConf, _ bool) (s string) {
	tf := heredoc.Doc(`
		terraform {
		    required_providers {
		        linux = { source = "lentidas/linux" }
		    }
		}

		provider "linux" {
		    alias = "test"
		    {{- .Provider.Serialize | nindent 4 }}
		}

		resource "linux_file" "file" {
		    provider = linux.test
		    path     = {{ .File.path }}
		    content  = {{ .File.content }}
		    overwrite = true

		    provider_override {
		        {{- .ProviderOverride.Serialize | nindent 8 }}
		    }
		}

		resource "linux_script" "dependent" {
		    provider = linux.test

		    lifecycle {
		        replace_triggered_by = [linux_file.file]
		    }

		    lifecycle_commands {
		        create = "true"
		        read   = "echo -n ok"
		        delete = "true"
		    }

		    provider_override {
		        {{- .ProviderOverride.Serialize | nindent 8 }}
		    }
		}
	`)

	s, err := conf.compile(tf)
	t.Log(s)
	require.NoError(t, err, "compile template failed")
	return
}
