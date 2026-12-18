package linux

import (
	"testing"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/acctest"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/stretchr/testify/require"
)

// Changing the connection settings of objects that share an id, while a script is replaced because its file changes,
// destroys the script with the stored settings and creates it with the new ones in the same apply.
func TestAccLinuxConnectionSettingsChangeWhileReplacing(t *testing.T) {
	file := `"/tmp/linux/` + acctest.RandString(16) + `"`
	before := tfConf{
		Provider:         testAccOverridenProvider,
		ProviderOverride: testAccProvider.Copy().With("id", `"shared"`).With(attrProviderTimeout, `"5m"`),
		File:             tfmap{"path": file, "content": `"one"`},
	}
	after := before.Copy(func(c *tfConf) {
		c.ProviderOverride.With(attrProviderTimeout, `"4m"`)
		c.File.With("content", `"two"`)
	})

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{Config: testAccLinuxConnectionSettingsChangeConfig(t, before)},
			{
				Config: testAccLinuxConnectionSettingsChangeConfig(t, after),
				Check:  resource.TestCheckResourceAttr("linux_script.dependent", "output", "ok"),
			},
		},
	})
}

func testAccLinuxConnectionSettingsChangeConfig(t *testing.T, conf tfConf) (s string) {
	tf := heredoc.Doc(`
		provider "linux" {
		    alias = "test"
		    {{- .Provider.Serialize | nindent 4 }}
		}

		resource "linux_file" "file" {
		    provider = linux.test
		    path    = {{ .File.path }}
		    content = {{ .File.content }}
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
