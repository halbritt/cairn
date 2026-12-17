package pluginpkg

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

const windowsName = "cairn-windows"

//go:embed windows/*.md
var windowsGuides embed.FS

// RenderWindows returns repository-relative files for the three Windows
// plugins and their public marketplace catalogs. source supplies the shared
// skills and docs/images/cairn.svg.
func RenderWindows(source fs.FS) (Files, error) {
	out := Files{}
	for _, harness := range []string{"claude", "codex", "agy"} {
		format := harnesses[harness]
		files := Files{}
		if err := copySkill(source, files, "cairn"); err != nil {
			return nil, err
		}
		if err := describeMemorySkill(files); err != nil {
			return nil, err
		}
		guide, err := windowsGuides.ReadFile(path.Join("windows", harness+".md"))
		if err != nil {
			return nil, err
		}
		files["README.md"] = guide

		description := "Search, read, save, and correct shared Cairn memory from native Windows " + format.displayName + "."
		manifest := metadata(windowsName, windowsVersion, description)
		manifest["author"] = object{"name": maintainer}
		server := mcpServer([]string{
			"ssh.exe", "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
			"-o", "IdentitiesOnly=yes", "-o", "ClearAllForwardings=yes", "cairn-mcp", "false",
		})
		switch harness {
		case "claude":
			server["type"] = "stdio"
			manifest["mcpServers"] = object{serverName: server}
		case "codex":
			manifest["skills"] = "./skills/"
			manifest["mcpServers"] = "./" + format.mcp
			manifest["interface"] = codexInterface("Cairn for Windows", "Use shared Cairn memory over Windows OpenSSH.")
			files.jsonFile(format.mcp, withServer(server))
		case "agy":
			manifest["displayName"] = "Cairn for Windows"
			manifest["logo"] = "assets/logo.svg"
			manifest["repository"] = "https://github.com/halbritt/cairn"
			manifest["suggestedPrompts"] = []string{
				"Check Cairn connection status and report the active collection",
				"Search Cairn memory for decisions or notes related to this project",
				"Save this finding to shared Cairn memory",
			}
			logo, err := fs.ReadFile(source, "docs/images/cairn.svg")
			if err != nil {
				return nil, fmt.Errorf("copy Windows logo: %w", err)
			}
			files["assets/logo.svg"] = logo
			files.jsonFile(format.mcp, withServer(server))
		}
		files.jsonFile(format.manifest, manifest)
		for file, content := range files {
			out[path.Join("plugins", format.windowsDir, file)] = content
		}
		if harness != "agy" {
			writeMarketplace(out, harness, RuntimeName, []marketplacePlugin{
				{windowsName, "Use shared Cairn memory from native Windows " + format.displayName + " over SSH."},
			})
		}
	}
	return out, nil
}

const claudeCatalogEntry = `    {
      "name": %q,
      "source": %q,
      "description": %q
    }`

const codexCatalogEntry = `    {
      "name": %q,
      "source": { "source": "local", "path": %q },
      "policy": { "installation": "AVAILABLE", "authentication": "ON_INSTALL" },
      "category": "Productivity"
    }`

type marketplacePlugin struct {
	name, description string
}

// RenderMarketplace returns the catalog for local Linux packages installed
// through Claude Code or Codex. Write each package under plugins/<name> in the
// same root as the catalog. name is the installer's stable marketplace ID.
func RenderMarketplace(harness, name string) (Files, error) {
	if harness != "claude" && harness != "codex" {
		return nil, fmt.Errorf("unsupported marketplace harness %q", harness)
	}
	if !identifier.MatchString(name) {
		return nil, fmt.Errorf("invalid marketplace name %q", name)
	}
	out := Files{}
	writeMarketplace(out, harness, name, []marketplacePlugin{
		{RuntimeName, memoryRuntime}, {SkillName, memorySkill},
	})
	return out, nil
}

func writeMarketplace(files Files, harness, name string, plugins []marketplacePlugin) {
	entries := make([]string, 0, len(plugins))
	for _, plugin := range plugins {
		dir := plugin.name
		if plugin.name == windowsName {
			dir = harnesses[harness].windowsDir
		}
		source := "./plugins/" + dir
		if harness == "claude" {
			entries = append(entries, fmt.Sprintf(claudeCatalogEntry, plugin.name, source, plugin.description))
		} else {
			entries = append(entries, fmt.Sprintf(codexCatalogEntry, plugin.name, source))
		}
	}
	catalogPath := ".agents/plugins/marketplace.json"
	header := "  \"interface\": { \"displayName\": \"Cairn\" },\n"
	if harness == "claude" {
		catalogPath = ".claude-plugin/marketplace.json"
		header = fmt.Sprintf("  \"metadata\": { \"description\": \"Claude Code integrations for Cairn shared memory.\" },\n  \"owner\": { \"name\": %q },\n", maintainer)
	}
	files[catalogPath] = []byte(fmt.Sprintf("{\n  \"name\": %q,\n%s  \"plugins\": [\n%s\n  ]\n}\n",
		name, header, strings.Join(entries, ",\n")))
}
