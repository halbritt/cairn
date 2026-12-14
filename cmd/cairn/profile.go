package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/halbritt/cairn/internal/collection"
	"github.com/halbritt/cairn/internal/statefile"
	"github.com/halbritt/cairn/localapi"
)

const profileHelp = `Cairn local API profiles (local operator)

  profile create --name NAME --collection NAME [--destination local|hosted] [--campaign-launcher]

Create or confirm an agent profile in CAIRN_HOME. The collection is the name
of the project or group whose notes this profile reads and writes. It is a
label, not a path; --repo is an alias. The destination defaults to
hosted. Choose local for a client that keeps Cairn results on this host.
Add --campaign-launcher only for a dedicated local host launcher profile
(hosted destination only); never grant it to ordinary agent profiles.
Pass the name to cairn agent --profile NAME. A running API must be restarted
by its operator to load changes. Token bytes stay in the owner-only file.
`

type profileCreation struct {
	Name             string `json:"name"`
	Principal        string `json:"principal"`
	Repo             string `json:"repo"`
	Destination      string `json:"destination"`
	CampaignLauncher bool   `json:"campaign_launcher,omitempty"`
	TokenFile        string `json:"token_file"`
	Identities       string `json:"identities"`
	Created          bool   `json:"created"`
}

func profileCommand(args []string) (any, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		return commandHelp(profileHelp), nil
	}
	if args[0] != "create" {
		return nil, invalid("unknown profile command; use profile --help")
	}
	f := flags("profile create")
	name := f.String("name", "", "local profile name")
	collectionName := collectionFlag(f, "project or group whose notes this profile shares; a name, not a path")
	destination := f.String("destination", "hosted", "delivery destination (local or hosted)")
	campaignLauncher := f.Bool("campaign-launcher", false, "authorize this dedicated local profile to register and drive headless campaign launchers")
	if err := f.Parse(args[1:]); err != nil {
		return nil, invalid(err.Error())
	}
	if f.NArg() != 0 || !agentProfileName.MatchString(*name) {
		return nil, invalid("profile create requires --name matching [a-z][a-z0-9-]{0,63} and no positional arguments")
	}
	repo, err := collectionName()
	if err != nil {
		return nil, err
	}
	if !collection.ValidName(repo) {
		return nil, invalid("--collection must name an exact collection (1-256 UTF-8 bytes, no wildcard, controls, or surrounding whitespace)")
	}
	if *destination != "local" && *destination != "hosted" {
		return nil, invalid("--destination must be local or hosted")
	}
	if *campaignLauncher && *destination != "hosted" {
		return nil, invalid("--campaign-launcher requires --destination hosted")
	}
	identity := localapi.Identity{Principal: "agent/" + *name, Repo: repo, Role: "agent", Destination: *destination, CampaignLauncher: *campaignLauncher}
	return provisionProfile(*name, identity)
}

func provisionProfile(name string, identity localapi.Identity) (any, error) {
	home, err := privateDataDirectory()
	if err != nil {
		return nil, err
	}
	unlock, err := lockIdentities(home)
	if err != nil {
		return nil, err
	}
	defer unlock()
	profiles := filepath.Join(home, "event-profiles")
	if err := makePrivateDirectory(profiles); err != nil {
		return nil, err
	}
	created := profileCreation{
		Name: name, Principal: identity.Principal, Repo: identity.Repo, Destination: identity.Destination, CampaignLauncher: identity.CampaignLauncher,
		TokenFile: filepath.Join(profiles, name+".token"), Identities: filepath.Join(home, "identities.json"),
	}
	entries, err := loadIdentityEntries(created.Identities)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(entries) > 0 {
		if err := validateIdentities(entries); err != nil {
			return nil, err
		}
	}
	token, err := readOwnedFile(created.TokenFile, "profile token", true, 4096)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		bound := entry.value
		if bound.Principal != identity.Principal {
			continue
		}
		secret := strings.TrimSpace(string(token))
		if secret == "" || !strings.EqualFold(bound.TokenSHA256, tokenDigest(secret)) || bound.Repo != identity.Repo || bound.Role != identity.Role || bound.Destination != identity.Destination || bound.Remote || bound.CampaignLauncher != identity.CampaignLauncher {
			return nil, invalid("existing identity does not match this profile, collection, destination, and launcher authority")
		}
		return created, removePendingProfileToken(created)
	}
	if len(entries) >= maxIdentities {
		return nil, invalid("the API's configured identity limit has been reached")
	}
	if err := publishProfile(created, identity, entries, token); err != nil {
		return nil, err
	}
	created.Created = true
	return created, removePendingProfileToken(created)
}

func pendingProfileToken(profile profileCreation) string {
	// Keep the unpublished token tied to the exact requested binding. A retry
	// can complete an interrupted write without importing an unrelated token.
	return filepath.Join(filepath.Dir(profile.TokenFile), "."+profile.Name+"."+tokenDigest(profile.Repo+"\x00"+profile.Destination)+".pending")
}

func removePendingProfileToken(profile profileCreation) error {
	err := os.Remove(pendingProfileToken(profile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return installationError("pending profile token", err)
	}
	return nil
}

func publishProfile(profile profileCreation, identity localapi.Identity, entries []identityEntry, existingToken []byte) error {
	pending := pendingProfileToken(profile)
	token, err := readOwnedFile(pending, "pending profile token", true, 4096)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if existingToken != nil && (token == nil || string(existingToken) != string(token)) {
		return invalid("profile token exists without a matching identity or pending provision")
	}
	if token == nil {
		secret, err := newToken()
		if err != nil {
			return installationError("generate profile token", err)
		}
		token = []byte(secret + "\n")
		if err := statefile.Replace(pending, token); err != nil {
			return installationError("pending profile token", err)
		}
	}
	secret := strings.TrimSpace(string(token))
	if secret == "" {
		return invalid("pending profile token is empty")
	}
	identity.TokenSHA256 = tokenDigest(secret)
	raw, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	bound := configuredIdentity{TokenSHA256: identity.TokenSHA256, Principal: identity.Principal, Repo: identity.Repo, Role: identity.Role, Destination: identity.Destination, CampaignLauncher: identity.CampaignLauncher}
	entries = append(entries, identityEntry{raw: raw, value: bound})
	if err := validateIdentities(entries); err != nil {
		return err
	}
	body, err := marshalIdentityEntries(entries)
	if err != nil {
		return err
	}
	if len(body) > 128*1024 {
		return invalid("identity configuration would exceed 128 KiB")
	}
	if existingToken == nil {
		if err := os.Link(pending, profile.TokenFile); err != nil {
			return installationError("publish profile token", err)
		}
	}
	// The token must survive a crash before its digest can become authoritative.
	if err := syncDirectory(filepath.Dir(profile.TokenFile)); err != nil {
		return installationError("profile directory", err)
	}
	if err := statefile.Replace(profile.Identities, body); err != nil {
		return installationError("identity configuration", err)
	}
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
