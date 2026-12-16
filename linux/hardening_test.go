package linux

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/acctest"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/stretchr/testify/require"
)

// These tests check the effect of the hardening on a real host. The validation and the redaction themselves are covered
// by the unit tests in permission_test.go and script-secrets_test.go.

func testAccHardeningConfig(t *testing.T, body string, args ...interface{}) string {
	t.Helper()
	tf := heredoc.Doc(`
		provider "linux" {
		    alias = "test"
		    {{- .Provider.Serialize | nindent 4 }}
		}
	`)
	s, err := tfConf{Provider: testAccProvider}.compile(tf)
	require.NoError(t, err, "compile template failed")
	s += fmt.Sprintf(body, args...)
	t.Log(s)
	return s
}

func TestAccLinuxStagedScriptIsPrivate(t *testing.T) {
	config := testAccHardeningConfig(t, `
		resource "linux_script" "staged" {
		    provider = linux.test
		    lifecycle_commands {
		        create = "true"
		        read   = "stat -c %%a \"$0\""
		        delete = "true"
		    }
		}
	`)

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.TestCheckResourceAttrWith("linux_script.staged", attrScriptOutput, func(v string) error {
					if got := strings.TrimSpace(v); got != "700" {
						return fmt.Errorf("the staged script has mode %q, expected 700", got)
					}
					return nil
				}),
			},
		},
	})
}

func TestAccLinuxFileModeAndWideIDs(t *testing.T) {
	prefix := "/tmp/linux-hardening-" + acctest.RandString(8)
	config := testAccHardeningConfig(t, `
		# A four digit mode is the same mode as the three digit one that stat reports.
		resource "linux_file" "four_digit_mode" {
		    provider = linux.test
		    path    = "%[1]s-mode"
		    content = "x\n"
		    mode    = "0644"
		}

		# Owner and group above 65535 are normal on real systems and must neither wrap around nor fail.
		resource "linux_file" "wide_ids" {
		    provider = linux.test
		    path    = "%[1]s-ids"
		    content = "x\n"
		    owner   = 100000
		    group   = 100001
		    mode    = "640"
		}

		data "linux_script" "inspect" {
		    provider = linux.test
		    lifecycle_commands {
		        read = "stat -c '%%n %%a %%u:%%g' '%[1]s-mode' '%[1]s-ids'"
		    }
		    depends_on = [linux_file.four_digit_mode, linux_file.wide_ids]
		}
	`, prefix)

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttrWith("data.linux_script.inspect", attrScriptOutput, func(v string) error {
						for _, want := range []string{prefix + "-mode 644 0:0", prefix + "-ids 640 100000:100001"} {
							if !strings.Contains(v, want) {
								return fmt.Errorf("expected %q on the host, got:\n%s", want, v)
							}
						}
						return nil
					}),
					// The host reports 644, and the suppressed diff keeps the configured 0644 from planning a change.
					resource.TestCheckResourceAttr("linux_file.four_digit_mode", attrFileMode, "644"),
				),
			},
			{
				// The refresh reads both files back. It used to fail on the wide IDs and to plan a diff for 0644.
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

func TestAccLinuxScriptFailedReadDoesNotLeakSensitiveEnvironment(t *testing.T) {
	flag := "/tmp/linux-hardening-" + acctest.RandString(8)
	config := testAccHardeningConfig(t, `
		# The read command succeeds until the flag file exists, which the file creates once the script is in place.
		resource "linux_script" "leak_check" {
		    provider = linux.test
		    lifecycle_commands {
		        create = "true"
		        read   = "[ ! -e \"$FAIL_FLAG\" ] && echo ok"
		        delete = "true"
		    }
		    environment           = { FAIL_FLAG = "%[1]s" }
		    sensitive_environment = { LEAK_CHECK = "%[2]s" }
		}

		resource "linux_file" "fail_flag" {
		    provider = linux.test
		    path       = "%[1]s"
		    content    = "x\n"
		    depends_on = [linux_script.leak_check]
		}
	`, flag, testSecret)

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{
				Config:             config,
				ExpectNonEmptyPlan: true, // the refresh after the apply fails, which forces a replacement
			},
			{
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check: resource.TestCheckResourceAttrWith("linux_script.leak_check", attrScriptFaultyOutput, func(v string) error {
					if v == "" {
						return fmt.Errorf("the failed read was not recorded")
					}
					if strings.Contains(v, testSecret) {
						return fmt.Errorf("the recorded read error contains the sensitive environment:\n%s", v)
					}
					return nil
				}),
			},
		},
	})
}

func TestAccLinuxScriptSensitiveEnvironmentReachesScript(t *testing.T) {
	config := testAccHardeningConfig(t, `
		resource "linux_script" "env_file" {
		    provider = linux.test
		    lifecycle_commands {
		        create = "true"
		        # The private file must be gone before the script runs, while its directory stays private until cleanup.
		        read   = "found=0; for envdir in \"$0\".env-*; do if [ -d \"$envdir\" ]; then found=1; [ ! -e \"$envdir/environment\" ] || exit 1; [ \"$(stat -c %%a \"$envdir\")\" = 700 ] || exit 1; fi; done; [ \"$found\" = 1 ] || exit 1; printf '%%s|%%s' \"$TOKEN\" \"$BOTH\""
		        delete = "true"
		    }
		    environment           = { BOTH = "public" }
		    sensitive_environment = { TOKEN = "%[1]s", BOTH = "secret" }
		}
	`, testSecret)

	resource.Test(t, resource.TestCase{
		PreCheck:  testAccPreCheckConnection(t),
		Providers: testAccProviders,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr("linux_script.env_file", attrScriptOutput, testSecret+"|secret"),
			},
		},
	})
}
