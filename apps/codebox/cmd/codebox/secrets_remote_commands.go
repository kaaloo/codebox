package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/etalab-ia/codebox/apps/codebox/internal/codebox"
	"github.com/etalab-ia/codebox/apps/codebox/internal/ui18n"
	"github.com/etalab-ia/codebox/packages/plugins"
	"github.com/etalab-ia/codebox/packages/secrets"
)

// `codebox secrets init` allocates a remote project ID, writes the v9
// manifest secrets block, and derives host-local binding hints from dotenv
// files available in the project. It never writes a value into the manifest.
func secretsInitCmd(args []string) (int, error) {
	return secretsInitCmdWithInvocation(InvocationContext{}, args)
}

func secretsInitCmdWithInvocation(inv InvocationContext, args []string) (int, error) {
	if len(args) != 0 {
		return 2, errors.New(ui18n.T("secrets.init.error.no_args"))
	}
	inv, err := inv.EnsureRegistry()
	if err != nil {
		return 1, err
	}
	if _, err := inv.Registry.SecretSource("gateway"); err != nil {
		return 1, fmt.Errorf("%w: %w", plugins.ErrSecretSourceUnconfigured, err)
	}
	root, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	manifest, err := projectSecretsManifest(root)
	if err != nil {
		return 1, err
	}
	if manifest.Secrets != nil {
		return 1, errors.New(ui18n.Tf("secrets.init.error.already_declared", map[string]any{"ProjectID": manifest.Secrets.ProjectID}))
	}
	client, err := gatewayClient()
	if err != nil {
		return 1, err
	}
	created, err := client.CreateProject(context.Background(), secrets.CreateProjectRequest{})
	if err != nil {
		return 1, err
	}

	hints, err := deriveSecretBindingHints(root)
	if err != nil {
		return 1, err
	}
	manifest.Secrets = &codebox.ProjectSecretsManifest{
		Source:    "gateway",
		ProjectID: created.ProjectID,
		Bindings:  hints,
	}
	if err := codebox.WriteProjectManifest(codebox.DefaultFS, codebox.ProjectManifestPath(root), *manifest); err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tf("secrets.init.done", map[string]any{"ProjectID": created.ProjectID}))
	return 0, nil
}

// deriveSecretBindingHints offers a conservative default: discovered dotenv
// variables are proxy-protected with no destination. The host must approve a
// real destination before startup; a manifest alone never authorises delivery.
func deriveSecretBindingHints(root string) ([]codebox.ProjectSecretBindingHint, error) {
	paths, err := discoverProjectDotenvFiles(root)
	if err != nil {
		return nil, err
	}
	paths, err = filterDevelopmentDotenvPaths(paths)
	if err != nil {
		return nil, err
	}
	files, err := readProjectSecretsFiles(root, paths)
	if err != nil {
		return nil, err
	}
	var out []codebox.ProjectSecretBindingHint
	for _, file := range files {
		names := make([]string, 0, len(file.Parsed.Values))
		for name := range file.Parsed.Values {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			out = append(out, codebox.ProjectSecretBindingHint{Component: file.Component, Name: name})
		}
	}
	return out, nil
}

// `codebox secrets push` reads the project's dotenv files, validates the
// component bundle, and pushes it to the gateway at the current revision.
func secretsPushCmd(args []string) (int, error) {
	if len(args) != 0 {
		return 2, errors.New(ui18n.T("secrets.push.error.no_args"))
	}
	root, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	projectID, err := requiredProjectID(root)
	if err != nil {
		return 1, err
	}
	client, err := gatewayClient()
	if err != nil {
		return 1, err
	}
	paths, err := discoverProjectDotenvFiles(root)
	if err != nil {
		return 1, err
	}
	paths, err = filterDevelopmentDotenvPaths(paths)
	if err != nil {
		return 1, err
	}
	files, err := readProjectSecretsFiles(root, paths)
	if err != nil {
		return 1, err
	}
	if len(files) == 0 {
		return 1, errors.New(ui18n.T("secrets.push.error.empty_bundle"))
	}
	components := map[string]map[string]string{}
	for _, file := range files {
		components[file.Component] = file.Parsed.Values
	}
	// Validate locally before sending a body that the gateway would reject.
	if _, err := secrets.MarshalBundle(components); err != nil {
		return 1, err
	}
	current, err := client.Resolve(context.Background(), projectID, nil)
	if err != nil {
		return 1, err
	}
	resp, err := client.PushSecrets(context.Background(), projectID, secrets.PushSecretsRequest{
		BaseRevision: current.Revision,
		Components:   components,
	})
	if err != nil {
		return 1, err
	}
	fmt.Println(ui18n.Tp("secrets.push.done", len(components), map[string]any{"Revision": resp.Revision}))
	return 0, nil
}

func secretsMembersCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 2, errors.New(ui18n.T("secrets.members.usage"))
	}
	root, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	projectID, err := requiredProjectID(root)
	if err != nil {
		return 1, err
	}
	client, err := gatewayClient()
	if err != nil {
		return 1, err
	}
	current, err := client.ListMembers(context.Background(), projectID)
	if err != nil {
		return 1, err
	}
	switch args[0] {
	case "list":
		fmt.Println(ui18n.Tf("secrets.members.list.header", map[string]any{
			"ProjectID": projectID,
			"Revision":  current.Revision,
		}))
		for _, entry := range current.Entries {
			fmt.Printf("  %s: %s\n", entry.Kind, entry.Value)
		}
		return 0, nil
	case "add", "remove":
		if len(args) != 2 {
			return 2, errors.New(ui18n.Tf("secrets.members.modify.usage", map[string]any{"Action": args[0]}))
		}
		kind, value, err := parseACLEntry(args[1])
		if err != nil {
			return 2, err
		}
		entries := append([]secrets.ACLEntry(nil), current.Entries...)
		if args[0] == "add" {
			entries = append(entries, secrets.ACLEntry{Kind: kind, Value: value})
		} else {
			kept := entries[:0]
			for _, e := range entries {
				if e.Kind == kind && e.Value == value {
					continue
				}
				kept = append(kept, e)
			}
			entries = kept
		}
		if _, err := client.UpdateMembers(context.Background(), projectID, secrets.UpdateMembersRequest{
			BaseRevision: current.Revision,
			Entries:      entries,
		}); err != nil {
			return 1, err
		}
		fmt.Println(ui18n.Tf("secrets.members.updated", map[string]any{"Action": args[0]}))
		return 0, nil
	default:
		return 2, errors.New(ui18n.Tf("secrets.members.error.unknown_subcommand", map[string]any{"Subcommand": args[0]}))
	}
}

func parseACLEntry(raw string) (secrets.EntryKind, string, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "siret:") {
		s := strings.TrimPrefix(raw, "siret:")
		if err := secrets.ValidateSIRET(s); err != nil {
			return "", "", err
		}
		return secrets.EntrySIRET, s, nil
	}
	email, err := secrets.NormalizeEmail(raw)
	if err != nil {
		return "", "", err
	}
	return secrets.EntryMember, email, nil
}

// ensureDeclaredBindingApprovals compares a schema-7 manifest's non-secret
// hints with the host-local binding approvals. A repository manifest is never
// an authorization: when a hint is missing or its destination/delivery changed,
// launch fails closed and the user must run the explicit binding approval. In
// a TTY, one consolidated confirmation screen explains the gap.
func ensureDeclaredBindingApprovals(root string) error {
	manifest, err := projectSecretsManifest(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(os.Getenv("CODEBOX_SECRET_SOURCE")) == "local" || !manifest.Secrets.UsesRemoteSource() || len(manifest.Secrets.Bindings) == 0 {
		return nil
	}
	store, err := projectSecretStoreForCLI(root, false)
	if err != nil {
		return err
	}
	record, err := codebox.ReadProjectSecretBindingsRecordFor(store)
	if err != nil {
		return err
	}
	existing := map[string]codebox.ProjectSecretBinding{}
	for _, b := range record.Bindings {
		existing[b.Component+"\x00"+b.Name] = b
	}
	var missing []string
	var changed []string
	for _, hint := range manifest.Secrets.Bindings {
		id := hint.Component + "\x00" + hint.Name
		b, ok := existing[id]
		if !ok {
			missing = append(missing, hint.Component+"#"+hint.Name)
			continue
		}
		wantGuest := hint.Delivery == codebox.ProjectSecretDeliveryGuest
		if b.GuestReadable() != wantGuest {
			changed = append(changed, hint.Component+"#"+hint.Name)
			continue
		}
		// Guest-readable approvals have no destinations by design; applying
		// the proxy rule here would make an otherwise valid approval
		// impossible to satisfy.
		if wantGuest {
			continue
		}
		// Empty hint destinations mean the host must choose at least one real
		// destination. A non-empty hint list is a versioned policy and must
		// match the host approval exactly.
		if len(hint.Destinations) == 0 {
			if len(b.Destinations) == 0 {
				changed = append(changed, hint.Component+"#"+hint.Name)
			}
		} else if !codebox.EqualStringSets(b.Destinations, hint.Destinations) {
			changed = append(changed, hint.Component+"#"+hint.Name)
		}
	}
	if len(missing) == 0 && len(changed) == 0 {
		return nil
	}
	sort.Strings(missing)
	sort.Strings(changed)
	message := ui18n.Tf("secrets.remote.approval.prompt_description", map[string]any{
		"Missing": len(missing),
		"Changed": len(changed),
	})
	if projectSecretsTTYFn() {
		ok, err := projectSecretsConfirmFn(ui18n.T("secrets.remote.approval.prompt_title"), message, false)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New(ui18n.T("secrets.remote.approval.error.not_approved"))
		}
	}
	return errors.New(ui18n.Tf("secrets.remote.approval.error.not_approved_counts", map[string]any{
		"Missing": len(missing),
		"Changed": len(changed),
	}))
}

func projectDeclaresSharedSecrets(root string) bool {
	if strings.TrimSpace(os.Getenv("CODEBOX_SECRET_SOURCE")) == "local" {
		return false
	}
	manifest, err := projectSecretsManifest(root)
	return err == nil && manifest.Secrets.UsesRemoteSource()
}

func validateRemoteBindingAgainstManifest(root string, binding codebox.ProjectSecretBinding) error {
	manifest, err := projectSecretsManifest(root)
	if err != nil {
		return err
	}
	if manifest.Secrets == nil {
		return errors.New(ui18n.T("secrets.remote.validate.no_shared_secrets"))
	}
	for _, hint := range manifest.Secrets.Bindings {
		if hint.Component != binding.Component || hint.Name != binding.Name {
			continue
		}
		wantGuest := hint.Delivery == codebox.ProjectSecretDeliveryGuest
		if binding.GuestReadable() != wantGuest {
			return errors.New(ui18n.Tf("secrets.remote.validate.delivery_mismatch", map[string]any{
				"Component": binding.Component,
				"Name":      binding.Name,
			}))
		}
		if wantGuest {
			return nil
		}
		if len(hint.Destinations) > 0 && !codebox.EqualStringSets(binding.Destinations, hint.Destinations) {
			return errors.New(ui18n.Tf("secrets.remote.validate.destinations_mismatch", map[string]any{
				"Component": binding.Component,
				"Name":      binding.Name,
			}))
		}
		if len(binding.Destinations) == 0 {
			return errors.New(ui18n.Tf("secrets.remote.validate.destination_required", map[string]any{
				"Component": binding.Component,
				"Name":      binding.Name,
			}))
		}
		return codebox.ValidateProjectSecretBindingForRemote("", binding)
	}
	return errors.New(ui18n.Tf("secrets.remote.validate.not_declared", map[string]any{
		"Component": binding.Component,
		"Name":      binding.Name,
	}))
}

// filterDevelopmentDotenvPaths rejects production-named dotenv files. Shared
// development secrets must never upload a `.env.production`, `.env.prod` or
// `production.env` file merely because it exists in the checkout.
func filterDevelopmentDotenvPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		base := strings.ToLower(filepath.Base(path))
		for _, forbidden := range []string{".env.production", ".env.prod", "production.env", "prod.env", "prd.env"} {
			if base == forbidden || strings.HasPrefix(base, forbidden+".") {
				return nil, errors.New(ui18n.Tf("secrets.push.error.production_dotenv", map[string]any{"Path": path}))
			}
		}
		out = append(out, path)
	}
	return out, nil
}
