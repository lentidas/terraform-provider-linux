package linux

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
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

func TestScriptReadSetupFailureIsNotAFaultyOutput(t *testing.T) {
	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		if isScriptRun(command) {
			return "", "working directory unavailable", 1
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
	require.True(t, diags.HasError(), "setup failure must fail refresh")
	require.Empty(t, rd.Get(attrScriptFaultyOutput), "setup failure must not plan recreation")
}

func TestScriptReadMissingInterpreterIsNotAFaultyOutput(t *testing.T) {
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		if isScriptRun(command) {
			return "", "interpreter not found", 1
		}
		return "", "", 0
	})
	res := scriptResource()
	rd := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{
			"create": "true", "read": "true", "delete": "true",
		}},
		"interpreter": []interface{}{"missing-interpreter"},
	})
	rd.SetId("managed")

	diags := res.ReadContext(context.Background(), rd, pool)
	require.True(t, diags.HasError(), "a missing interpreter must fail refresh")
	require.Empty(t, rd.Get(attrScriptFaultyOutput), "a missing interpreter must not plan recreation")
	require.True(t, containsAny(commands(), "command -v -- missing-interpreter"),
		"the interpreter must be checked before the start marker")
}

// Temporary files left behind must not undo, or hide, what a successful script already did.
func TestScriptCleanupFailureAfterSuccessIsAWarning(t *testing.T) {
	newPool := func(t *testing.T) *linuxPool {
		pool, _ := recordingPool(t, func(command string) (string, string, int) {
			switch {
			case strings.HasPrefix(command, "scp "):
				return scpAck, "", 0
			case isScriptRun(command):
				return "ok", "", 0
			case strings.Contains(command, "rm -rf "):
				return "", "cleanup failed", 1
			}
			return "", "", 0
		})
		return pool
	}
	config := map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{
			"create": "true", "read": "echo ok", "delete": "true",
		}},
	}
	requireOnlyWarnings := func(t *testing.T, diags diag.Diagnostics) {
		t.Helper()
		require.False(t, diags.HasError(), "%v", diags)
		require.NotEmpty(t, diags, "the cleanup failure must still be reported")
		for _, diagnostic := range diags {
			require.Equal(t, diag.Warning, diagnostic.Severity)
		}
	}

	t.Run("create", func(t *testing.T) {
		res := scriptResource()
		rd := schema.TestResourceDataRaw(t, res.Schema, config)
		requireOnlyWarnings(t, res.CreateContext(context.Background(), rd, newPool(t)))
		require.NotEmpty(t, rd.Id(), "the created resource must be tracked")
		require.Equal(t, "ok", rd.Get(attrScriptOutput))
	})
	t.Run("read", func(t *testing.T) {
		res := scriptResource()
		rd := schema.TestResourceDataRaw(t, res.Schema, config)
		rd.SetId("managed")
		requireOnlyWarnings(t, res.ReadContext(context.Background(), rd, newPool(t)))
		require.Empty(t, rd.Get(attrScriptFaultyOutput))
	})
	t.Run("delete", func(t *testing.T) {
		res := scriptResource()
		rd := schema.TestResourceDataRaw(t, res.Schema, config)
		rd.SetId("managed")
		requireOnlyWarnings(t, res.DeleteContext(context.Background(), rd, newPool(t)))
	})
}

func TestScriptDirtyOutputRedactsSensitiveEnvironment(t *testing.T) {
	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		switch {
		case strings.HasPrefix(command, "scp "):
			return scpAck, "", 0
		case isScriptRun(command):
			return "token=" + testSecret, "", 0
		}
		return "", "", 0
	})
	res := scriptResource()
	rd := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{
			"create": "true", "read": "true", "delete": "true",
		}},
		"sensitive_environment": map[string]interface{}{"TOKEN": testSecret},
	})
	rd.SetId("managed")
	require.NoError(t, rd.Set(attrScriptOutput, "old"))

	diags := res.ReadContext(context.Background(), rd, pool)
	require.False(t, diags.HasError(), "%v", diags)
	require.Contains(t, rd.Get(attrScriptDirtyOutput), "token=***")
	require.NotContains(t, rd.Get(attrScriptDirtyOutput), testSecret)
}

func TestScriptReadNonzeroExitIsFaultyOutput(t *testing.T) {
	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		if isScriptRun(command) {
			return "", scriptStartedMarker + "\nread failed", 1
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
	require.False(t, diags.HasError(), "%v", diags)
	require.NotEmpty(t, rd.Get(attrScriptFaultyOutput), "a genuine nonzero read exit must retain recreate behavior")
	require.NotContains(t, rd.Get(attrScriptFaultyOutput), scriptStartedMarker)
}

func TestScriptReadCleanupFailureIsAnErrorNotFaultyOutput(t *testing.T) {
	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		switch {
		case strings.HasPrefix(command, "scp -vt "):
			return scpAck, "", 0
		case strings.HasPrefix(command, "mkdir -m 700 -- "):
			return "", "", 0
		case isScriptRun(command):
			return "", scriptStartedMarker + "\nread failed", 1
		case strings.Contains(command, ".env-") && strings.Contains(command, "rm -rf "):
			return "", "cleanup failed", 1
		}
		return "", "", 0
	})
	res := scriptResource()
	rd := schema.TestResourceDataRaw(t, res.Schema, map[string]interface{}{
		"lifecycle_commands": []interface{}{map[string]interface{}{
			"create": "true", "read": "true", "delete": "true",
		}},
		"sensitive_environment": map[string]interface{}{"TOKEN": testSecret},
	})
	rd.SetId("managed")

	diags := res.ReadContext(context.Background(), rd, pool)
	require.True(t, diags.HasError(), "cleanup failure must fail refresh")
	require.Empty(t, rd.Get(attrScriptFaultyOutput), "cleanup failure must not plan recreation")
	for _, diagnostic := range diags {
		require.NotContains(t, diagnostic.Summary+diagnostic.Detail, testSecret)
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
	require.Regexp(t, regexp.MustCompile(`sh `+quoted+` \) ;}$`), commands()[2])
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
				`printf '%s|%s|%s|%s' "$TOKEN" "$PLAIN" "$BOTH" "$PATH"`
			require.NoError(t, os.WriteFile(scriptPath, []byte(body), 0o700))
			sc := &script{
				workdir: root,
				env:     env{"PLAIN": "p", "BOTH": "public"},
				sensitiveEnv: env{
					"TOKEN": testSecret + " 'quoted'\nline",
					"BOTH":  "secret",
					"PATH":  "/path/that/does/not/exist",
					"IFS":   ":",
				},
				interpreter: []string{shell},
			}
			require.NoError(t, os.WriteFile(envPath, []byte(sc.sensitiveEnv.exports()), 0o600))
			pool := shellPool(t, shell, root)

			command := sc.command(scriptPath, envPath)
			require.NotContains(t, command, testSecret)
			stdout := new(strings.Builder)
			require.NoError(t, pool.def.exec(context.Background(), &remote.Cmd{Command: command, Stdout: stdout}))

			require.Equal(t, testSecret+" 'quoted'\nline|p|secret|/path/that/does/not/exist", stdout.String(),
				"sensitive values win on duplicates and do not break wrapper cleanup")
			require.NoFileExists(t, envPath, "the file is removed before the script runs")
		})
	}
}

func TestScriptSensitiveEnvironmentUsesPrivateStagingAndReportsCleanupFailure(t *testing.T) {
	var envDir string
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		switch {
		case strings.HasPrefix(command, "mkdir -m 700 -- "):
			envDir = strings.TrimPrefix(command, "mkdir -m 700 -- ")
		case strings.HasPrefix(command, "scp -vt "):
			return scpAck, "", 0
		case isScriptRun(command):
			return "", "", 0
		case strings.Contains(command, "rm -rf ") && strings.Contains(command, ".env-"):
			return "", "cleanup failed", 1
		}
		return "", "", 0
	})
	sc := &script{
		l:            pool.def,
		workdir:      ".",
		sensitiveEnv: env{"TOKEN": testSecret},
		interpreter:  []string{"sh"},
		body:         "true",
	}

	_, err := sc.exec(context.Background())
	require.ErrorContains(t, err, "remove sensitive environment staging directory")
	require.NotContains(t, err.Error(), testSecret)

	var mkdirCommand, envUpload, runCommand string
	for _, command := range commands() {
		switch {
		case strings.HasPrefix(command, "mkdir -m 700 -- "):
			mkdirCommand = command
		case envDir != "" && strings.Contains(command, "scp -vt "):
			envUpload = command
		case isScriptRun(command):
			runCommand = command
		}
	}
	require.Regexp(t, regexp.MustCompile(`^mkdir -m 700 -- .+\.env-[0-9a-f-]{36}$`), mkdirCommand)
	require.Contains(t, envUpload, strings.Trim(envDir, "'"))
	require.Contains(t, runCommand, "/bin/rm -f -- ")
	require.NotContains(t, runCommand, testSecret)
}

func TestScriptDoesNotRemovePreexistingSensitiveStagingDirectory(t *testing.T) {
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp -vt ") {
			return scpAck, "", 0
		}
		if strings.HasPrefix(command, "mkdir -m 700 -- ") {
			return "", "file exists", 1
		}
		return "", "", 0
	})
	sc := &script{
		l:            pool.def,
		workdir:      ".",
		sensitiveEnv: env{"TOKEN": testSecret},
		interpreter:  []string{"sh"},
		body:         "true",
	}

	_, err := sc.exec(context.Background())
	require.Error(t, err)
	for _, command := range commands() {
		require.False(t, strings.Contains(command, ".env-") && strings.Contains(command, "rm -rf "),
			"failed exclusive mkdir must not remove a path it did not create: %s", command)
	}
}

// holdHostAfterRun makes the host busy with another resource's command right after the script ran, as a package
// installation does, so that the cleanup of the script has to wait for its turn.
func holdHostAfterRun(t *testing.T, pool *atomic.Pointer[linuxPool], busy time.Duration) func(string) {
	t.Helper()
	var once sync.Once
	return func(command string) {
		if !isScriptRun(command) {
			return
		}
		once.Do(func() {
			go func() {
				unlock, err := pool.Load().def.lock(context.Background())
				if err != nil {
					return
				}
				time.Sleep(busy)
				unlock()
			}()
			// The holder has to be queued before the run ends, so that it gets the host before the cleanup does.
			time.Sleep(50 * time.Millisecond)
		})
	}
}

// The commands of other resources on the same host can run for minutes. The time the cleanup waits for its turn must not
// count against the budget of its own command, or the temporary script stays behind.
func TestScriptCleanupWaitsForABusyHost(t *testing.T) {
	scriptCleanupRun = 200 * time.Millisecond
	t.Cleanup(func() { scriptCleanupRun = 10 * time.Second })

	var ref atomic.Pointer[linuxPool]
	hold := holdHostAfterRun(t, &ref, 600*time.Millisecond)
	pool, commands := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		hold(command)
		return "", "", 0
	})
	ref.Store(pool)
	sc := &script{l: pool.def, workdir: ".", interpreter: []string{"sh"}, body: "true"}

	_, err := sc.exec(context.Background())
	require.NoError(t, err)
	require.True(t, containsAny(commands(), "rm -rf "), "the temporary script must be removed")
}

// A host that stays busy for longer than the provider timeout still has to be reported, so the file is not lost silently.
func TestScriptCleanupGivesUpAfterTheProviderTimeout(t *testing.T) {
	var ref atomic.Pointer[linuxPool]
	hold := holdHostAfterRun(t, &ref, 1500*time.Millisecond)
	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		if strings.HasPrefix(command, "scp ") {
			return scpAck, "", 0
		}
		hold(command)
		return "", "", 0
	})
	ref.Store(pool)
	pool.def.connInfo["timeout"] = "300ms"
	sc := &script{l: pool.def, workdir: ".", interpreter: []string{"sh"}, body: "true"}

	start := time.Now()
	_, err := sc.exec(context.Background())
	var cleanupErr *scriptCleanupError
	require.ErrorAs(t, err, &cleanupErr)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 1200*time.Millisecond, "the wait must end with the provider timeout")
}

// Once the cleanup has its turn, a command that never finishes must not hold it for longer than the budget of the command.
func TestScriptCleanupBoundsItsOwnCommand(t *testing.T) {
	scriptCleanupRun = 150 * time.Millisecond
	t.Cleanup(func() { scriptCleanupRun = 10 * time.Second })

	pool, _ := recordingPool(t, func(command string) (string, string, int) {
		switch {
		case strings.HasPrefix(command, "scp "):
			return scpAck, "", 0
		case strings.Contains(command, "rm -rf "):
			time.Sleep(500 * time.Millisecond)
			return "", "", -2 // the test server drops the connection
		}
		return "", "", 0
	})
	sc := &script{l: pool.def, workdir: ".", interpreter: []string{"sh"}, body: "true"}

	start := time.Now()
	_, err := sc.exec(context.Background())
	var cleanupErr *scriptCleanupError
	require.ErrorAs(t, err, &cleanupErr)
	require.Less(t, time.Since(start), 450*time.Millisecond, "the command must be cut off at its budget")
}
