package linux

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"al.essio.dev/pkg/shellescape"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/hashicorp/terraform/communicator/remote"
	"github.com/stretchr/testify/require"
)

// scpAck answers the four acknowledgements an SCP upload of one file waits for.
const scpAck = "\x00\x00\x00\x00"

func isScriptRun(command string) bool { return strings.HasPrefix(command, "{ mkdir -p ") }

// A connection that breaks while `read` runs says nothing about the managed object, so it must fail the refresh instead
// of planning a recreation that skips `delete`.
func TestScriptReadTransportFailureIsNotAFaultyOutput(t *testing.T) {
	for name, status := range map[string]int{"missing exit status": -1, "dropped connection": -2} {
		t.Run(name, func(t *testing.T) {
			pool, _ := recordingPool(t, func(command string) (string, string, int) {
				switch {
				case strings.HasPrefix(command, "scp "):
					return scpAck, "", 0
				case isScriptRun(command):
					return "", "", status
				}
				return "", "", 0
			})
			res := scriptResource()
			rd := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
				"lifecycle_commands": []interface{}{map[string]interface{}{
					"create": "true", "read": "true", "delete": "true",
				}},
			})
			rd.SetId("managed")

			diags := res.ReadContext(context.Background(), rd, pool)
			require.True(t, diags.HasError(), "a transport failure must be reported")
			require.Empty(t, rd.Get(attrScriptFaultyOutput))
		})
	}
}

func TestReservePathTransportFailureIsNotAnExistingPath(t *testing.T) {
	pool, _ := recordingPool(t, func(string) (string, string, int) { return "", "", -1 })

	err := pool.def.reservePath(context.Background(), "/srv/new")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "exist")
}

func TestScriptRunsOneCharacterBody(t *testing.T) {
	for name, interpreter := range map[string][]string{"interpreter": {"sh"}, "shebang": nil} {
		t.Run(name, func(t *testing.T) {
			pool, _ := recordingPool(t, func(command string) (string, string, int) {
				if strings.HasPrefix(command, "scp ") {
					return scpAck, "", 0
				}
				return "", "", 0
			})
			sc := &script{l: pool.def, workdir: ".", interpreter: interpreter, body: ":"}

			_, err := sc.exec(context.Background())
			require.NoError(t, err)
		})
	}
}

func TestScriptPathIsQuotedOnlyForTheShell(t *testing.T) {
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		return "", "", 0
	})
	pool.def.connInfo["script_path"] = "/tmp/a b/s_%RAND%.sh"
	sc := &script{l: pool.def, workdir: ".", interpreter: []string{"sh"}, body: "true"}

	_, err := sc.exec(context.Background())
	require.NoError(t, err)
	quoted := `'/tmp/a b/s_[0-9]+\.sh'`
	require.Contains(t, commands(), "scp -vt '/tmp/a b'")
	require.Regexp(t, regexp.MustCompile(`^chmod 0700 `+quoted+`$`), commands()[1])
	require.Regexp(t, regexp.MustCompile(`sh `+quoted+` ;}$`), commands()[2])
	require.Regexp(t, regexp.MustCompile(`rm -rf `+quoted+` ;}$`), commands()[3], "cleanup removes the uploaded script")
}

// Changing only the interpreter can change what `read` prints, so it must be planned as unknown and run again.
func TestScriptInterpreterChangeRefreshesOutput(t *testing.T) {
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		switch {
		case strings.HasPrefix(command, "scp "):
			return scpAck, "", 0
		case isScriptRun(command) && strings.Contains(command, "bash "):
			return "new", "", 0
		}
		return "", "", 0
	})
	res := scriptResource()
	lifecycle := map[string]interface{}{"create": "true", "read": "echo", "delete": "true"}
	old := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{lifecycle}, "interpreter": []interface{}{"sh"},
	})
	old.SetId("managed")
	require.NoError(t, old.Set(attrScriptOutput, "old"))
	cfg := terraform.NewResourceConfigRaw(map[string]interface{}{
		"lifecycle_commands": []interface{}{lifecycle}, "interpreter": []interface{}{"bash"},
	})

	diff, err := res.Diff(context.Background(), old.State(), cfg, pool)
	require.NoError(t, err)
	require.NotNil(t, diff.Attributes[attrScriptOutput], "output must be part of the plan")
	require.True(t, diff.Attributes[attrScriptOutput].NewComputed, "output must be unknown in the plan")

	state, diags := res.Apply(context.Background(), old.State(), diff, pool)
	require.False(t, diags.HasError(), "%v", diags)
	require.Equal(t, "new", state.Attributes[attrScriptOutput])
	require.True(t, containsAny(commands(), "bash "), "read must run with the new interpreter")
}

// The wrapper must give the script the sensitive values without them ever being part of a command line.
func TestScriptSensitiveEnvironmentFile(t *testing.T) {
	for _, shell := range installedShells() {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			root := t.TempDir()
			scriptPath := filepath.Join(root, "s.sh")
			envPath := filepath.Join(root, "s.env")
			body := `[ -e ` + shellescape.Quote(envPath) + ` ] && echo "env file still present"; ` +
				`printf '%s|%s|%s' "$TOKEN" "$PLAIN" "$BOTH"`
			require.NoError(t, os.WriteFile(scriptPath, []byte(body), 0o700))
			sc := &script{
				workdir:      root,
				env:          env{"PLAIN": "p", "BOTH": "public"},
				sensitiveEnv: env{"TOKEN": testSecret + " 'quoted'\nline", "BOTH": "secret"},
				interpreter:  []string{shell},
			}
			require.NoError(t, os.WriteFile(envPath, []byte(sc.sensitiveEnv.exports()), 0o600))
			pool := shellPool(t, shell, root)

			command := sc.command(scriptPath, envPath)
			require.NotContains(t, command, testSecret)
			stdout := new(strings.Builder)
			require.NoError(t, pool.def.exec(context.Background(), &remote.Cmd{Command: command, Stdout: stdout}))

			require.Equal(t, testSecret+" 'quoted'\nline|p|secret", stdout.String(), "sensitive values win on duplicates")
			require.NoFileExists(t, envPath, "the file is removed before the script runs")
		})
	}
}
