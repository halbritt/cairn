package pluginpkg

import (
	"context"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
)

var validateNative = flag.Bool("validate-native-plugins", false, "run the installed Claude Code, Antigravity and Muse package validators")
var validateOpenCodeSkill = flag.Bool("validate-opencode-skill", false, "run the generated OpenCode skill plugin with Node")

func TestNativeValidators(t *testing.T) {
	if !*validateNative {
		t.Skip("pass -args -validate-native-plugins to run the installed validators")
	}
	source := os.DirFS(filepath.Join("..", ".."))
	for _, validator := range []struct {
		harness string
		program string
		args    []string
	}{
		{"claude", "claude", []string{"plugin", "validate", "--strict"}},
		{"agy", "agy", []string{"plugin", "validate", "--strict", "--json"}},
		{"muse", "muse", []string{"plugins", "validate", "--json"}},
	} {
		t.Run(validator.harness, func(t *testing.T) {
			packages, err := Render(source, fixtureOptions(validator.harness, "messaging"))
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{RuntimeName, SkillName} {
				t.Run(name, func(t *testing.T) {
					dir := filepath.Join(t.TempDir(), name)
					writeFiles(t, dir, packages[name])
					runClient(t, validator.program, append(append([]string{}, validator.args...), dir)...)
				})
			}
		})
	}
}

func TestOpenCodeSkillRegistration(t *testing.T) {
	if !*validateOpenCodeSkill {
		t.Skip("pass -args -validate-opencode-skill to execute the generated skill plugin")
	}
	source := os.DirFS(filepath.Join("..", ".."))
	// The OpenCode adapter is an independent piece. Exercise the generated
	// skill plugin with the real skill assets and the same stub as the snapshots.
	for _, access := range []string{"messaging", "memory", "read-only"} {
		t.Run(access, func(t *testing.T) {
			fixture := makeOpenCodeSource(t, source)
			packages, err := Render(fixture, fixtureOptions("opencode", access))
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(t.TempDir(), "skills with spaces")
			writeFiles(t, root, packages[SkillName])
			runClient(t, "node", "--input-type=module", "--eval", openCodeSkillCheck, filepath.Join(root, "plugin.js"), access)
		})
	}
}

func makeOpenCodeSource(t *testing.T, source fs.FS) fs.FS {
	t.Helper()
	fixture := fstest.MapFS{openCodeAdapterSource: testSource[openCodeAdapterSource]}
	err := fs.WalkDir(source, "skills", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(source, file)
		if err == nil {
			fixture[file] = &fstest.MapFile{Data: content}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func runClient(t *testing.T, program string, args ...string) {
	t.Helper()
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = home
	// Validators and the Node test have no reason to inherit credentials,
	// workspace config, or installed harness homes.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"CI=1",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, out)
	}
	t.Logf("%s %v\n%s", program, args, out)
}

const openCodeSkillCheck = `import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { pathToFileURL } from "node:url"
const [, pluginPath, access] = process.argv
const { default: plugin } = await import(pathToFileURL(pluginPath))
const skills = []
await plugin.setup({ skill: { transform: f => f({ add: skill => skills.push(skill) }) } })
const names = access === "messaging" ? ["cairn", "cairn-coordinator"] : ["cairn"]
assert.deepEqual(skills.map(skill => skill.id), names)
for (const skill of skills) {
  assert.equal(skill.name, skill.id)
  assert.ok(skill.description.startsWith("Use "))
  if (access !== "messaging") assert.doesNotMatch(skill.description, /messaging|inbox/i)
  assert.ok(skill.path.includes("skills with spaces"))
  const body = readFileSync(skill.path, "utf8")
  assert.ok(body.includes(skill.content))
  assert.ok(!skill.content.startsWith("---"))
  assert.ok(skill.content.length > 100)
}
`
