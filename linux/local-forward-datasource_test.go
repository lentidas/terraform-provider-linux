package linux

import (
	"strconv"
	"testing"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/stretchr/testify/require"
)

// The forward goes to the sshd of the test host itself, so the test needs no other service and no internet access.
func TestAccLinuxLocalForwardDatasourceBasic(t *testing.T) {
	testAccLinuxLocalForward(t, tfmap{})
}

func TestAccLinuxLocalForwardDatasourceExplicitPort(t *testing.T) {
	testAccLinuxLocalForward(t, tfmap{attrLocalForwardLPort: strconv.Itoa(freeLocalPort(t))})
}

func testAccLinuxLocalForward(t *testing.T, extra tfmap) {
	forward := tfmap{
		attrLocalForwardRHost: `"127.0.0.1"`,
		attrLocalForwardRPort: `22`,
		attrLocalForwardLHost: `"127.0.0.1"`,
	}
	for k, v := range extra {
		forward[k] = v
	}
	conf := tfConf{Provider: testAccProvider, LocalForward: forward}

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{
				Config: testAccLinuxLocalForwardDatasourceBasic(t, conf),
			},
		},
	})
}

// The forward only lives as long as the provider process, which the CLI stops after the last object that uses the
// provider. The data source is therefore read during apply, and the probe is a resource of the same provider, so the
// forward is still there while the probe runs.
func testAccLinuxLocalForwardDatasourceBasic(t *testing.T, conf tfConf) (s string) {
	tf := heredoc.Doc(`
		provider "linux" {
			alias = "test"
		    {{- .Provider.Serialize | nindent 4 }}
		}

		resource "linux_script" "ready" {
			provider = linux.test
			lifecycle_commands {
				create = "true"
				read   = "true"
				delete = "true"
			}
		}

		data "linux_local_forward" "test" {
			provider   = linux.test
			depends_on = [linux_script.ready]
			{{ .LocalForward.Serialize | nindent 4 }}
		}

		resource "linux_script" "probe" {
			provider = linux.test
			lifecycle_commands {
				create = "true"
				read   = "true"
				delete = "true"
			}

			provisioner "local-exec" {
				command = "ssh-keyscan -T 5 -t ed25519 -p ${data.linux_local_forward.test.port} ${data.linux_local_forward.test.host} | grep -q ssh-ed25519"
			}
		}
	`)

	s, err := conf.compile(tf)
	t.Log(s)
	require.NoError(t, err, "compile template failed")
	return
}
