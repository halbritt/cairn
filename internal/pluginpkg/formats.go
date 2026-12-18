package pluginpkg

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

func renderShellPackages(harness string, runtime, skills Files, runtimeText, skillText string, mcp, hook []string, cairnHome string) {
	format := harnesses[harness]
	runtimeManifest := metadata(RuntimeName, linuxVersion, runtimeText)
	skillManifest := metadata(SkillName, linuxVersion, skillText)
	switch harness {
	case "claude":
		runtimeManifest["author"] = object{"name": maintainer}
		skillManifest["author"] = object{"name": maintainer}
	case "codex":
		runtimeManifest["mcpServers"] = "./" + format.mcp
		runtimeManifest["interface"] = codexInterface("Cairn", runtimeText)
		skillManifest["skills"] = "./skills/"
		skillManifest["interface"] = codexInterface("Cairn Skill", skillText)
	case "agy":
		runtimeManifest["displayName"] = "Cairn"
		skillManifest["displayName"] = "Cairn Skill"
	}
	runtime.jsonFile(format.manifest, runtimeManifest)
	skills.jsonFile(format.manifest, skillManifest)
	server := mcpServer(mcp)
	if cairnHome != "" {
		server["env"] = object{"CAIRN_HOME": cairnHome}
	}
	runtime.jsonFile(format.mcp, withServer(server))

	events := object{}
	for _, event := range format.events {
		argv := hookArgv(hook, event)
		command := shellCommand(argv)
		if cairnHome != "" {
			command = "export CAIRN_HOME=" + shellWord(cairnHome) + "; " + command
		}
		handler := object{"type": "command", "command": command, "timeout": event.seconds}
		if harness == "codex" && (event.name == "SessionStart" || event.name == "UserPromptSubmit") {
			handler["additionalContextLimit"] = 12000
		}
		if harness == "agy" {
			events[event.name] = []object{handler}
		} else {
			events[event.name] = []object{{"hooks": []object{handler}}}
		}
	}
	if harness == "agy" {
		runtime.jsonFile("hooks.json", object{RuntimeName: events})
	} else {
		runtime.jsonFile("hooks/hooks.json", object{"hooks": events})
	}
}

func codexInterface(displayName, description string) object {
	return object{"displayName": displayName, "shortDescription": description, "category": "Productivity"}
}

func hookArgv(prefix []string, event hookEvent) []string {
	return append(append([]string{}, prefix...), "--event", event.name)
}

func shellCommand(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		words[i] = shellWord(arg)
	}
	return guardedExec(words[0], strings.Join(words, " "))
}

// shellWord quotes one word for POSIX sh.
func shellWord(arg string) string {
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}

// guardedExec exits quietly when Cairn's program is missing. Its own text has no
// slash because Muse reads an argument with one as a file inside the package.
func guardedExec(program, command string) string {
	return "[ -x " + program + " ] || exit 0; exec " + command
}

func renderMuse(runtime, skills Files, runtimeText, skillText string, names, mcp, hook []string) {
	hooks := []object{}
	for _, event := range harnesses["muse"].events {
		wrapper := []string{"sh", "-c", guardedExec(`"$1"`, `"$@"`), "cairn-hook"}
		hooks = append(hooks, object{
			"id": strings.ToLower(event.name), "event": event.name,
			"command": append(wrapper, hookArgv(hook, event)...), "timeoutMs": event.seconds * 1000,
		})
	}
	museSkills := []object{}
	for _, name := range names {
		museSkills = append(museSkills, object{"id": name, "path": path.Join("skills", name, "SKILL.md"), "enabledDefault": true})
	}
	manifest := harnesses["muse"].manifest
	runtime.jsonFile(manifest, museManifest(RuntimeName, "Cairn", runtimeText, []object{}, hooks,
		[]object{{"id": serverName, "transport": "stdio", "command": mcp}}))
	skills.jsonFile(manifest, museManifest(SkillName, "Cairn Skill", skillText, museSkills, []object{}, []object{}))
}

func museManifest(name, displayName, description string, skills, hooks, servers []object) object {
	manifest := metadata(name, linuxVersion, description)
	manifest["schemaVersion"] = 1
	manifest["displayName"] = displayName
	manifest["compat"] = object{"source": "native", "manifestDir": ".muse-plugin"}
	manifest["capabilities"] = object{
		"skills": skills, "commands": []object{}, "reminders": []object{}, "hooks": hooks, "mcpServers": servers,
	}
	return manifest
}

func renderHermes(skills Files, skillText string, mcp []string) {
	format := harnesses["hermes"]
	manifest := metadata(SkillName, linuxVersion, skillText)
	manifest["$schema"] = portableSchema + "plugin.schema.json"
	skills.jsonFile(format.manifest, manifest)
	server := mcpServer(mcp)
	server["type"] = "stdio"
	config := withServer(server)
	config["$schema"] = portableSchema + "mcp.schema.json"
	skills.jsonFile(format.mcp, config)
}

func renderOpenCode(source fs.FS, opts Options, runtime, skills Files, names, mcp, hook []string) error {
	adapter, err := fs.ReadFile(source, openCodeAdapterSource)
	if err != nil {
		return fmt.Errorf("copy OpenCode adapter: %w", err)
	}
	if len(adapter) == 0 {
		return fmt.Errorf("OpenCode adapter is empty")
	}
	if !validCollection(opts.Collection) {
		return fmt.Errorf("OpenCode package requires a collection naming the repository")
	}
	runtime["plugin.js"] = adapter
	runtime["package.js"] = []byte(openCodePackageEntry)
	runtime.jsonFile("cairn.json", object{"mcpCommand": mcp, "hookCommand": hook, "collection": opts.Collection})
	manifest := harnesses["opencode"].manifest
	// OpenCode 2 resolves a plugin directory through package.json exports and
	// ignores main; main stays for other package tools.
	for name, entry := range map[string]string{RuntimeName: "./package.js", SkillName: "./plugin.js"} {
		(Packages{RuntimeName: runtime, SkillName: skills})[name].jsonFile(manifest,
			object{"name": name, "version": linuxVersion, "type": "module", "main": entry, "exports": object{".": entry}})
	}

	encodedNames, err := json.Marshal(names)
	if err != nil {
		return err
	}
	skills["plugin.js"] = []byte(fmt.Sprintf(openCodeSkill, encodedNames))
	return nil
}

// openCodePackageEntry is the runtime package's entry point. It selects the
// adapter's package route, which reads cairn.json and says so when it cannot;
// the adapter's default export keeps the older staged route.
const openCodePackageEntry = "export { packagePlugin as default } from \"./plugin.js\"\n"

const openCodeSkill = `import { readFileSync } from "node:fs"
import { fileURLToPath } from "node:url"

export default { id: "cairn-skill", async setup(ctx) {
  await ctx.skill.transform(event => {
    for (const name of %s) {
      const path = fileURLToPath(new URL("./skills/" + name + "/SKILL.md", import.meta.url))
      const text = readFileSync(path, "utf8")
      const [, front, body] = text.match(/^---\r?\n([\s\S]*?)\r?\n---\r?\n([\s\S]*)$/)
      const description = front.match(/^description:[ \t]+(.+)$/m)[1].trim()
      event.add({ id: name, name, path, content: body.trim(),
        description: description.startsWith('"') ? JSON.parse(description) : description })
    }
  })
} }
`
