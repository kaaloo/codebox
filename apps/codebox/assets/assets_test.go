package assets

import (
	"strings"
	"testing"
)

func TestReadEveryAsset(t *testing.T) {
	for _, name := range Files {
		data, err := Read(name)
		if err != nil {
			t.Fatalf("Read(%q): %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("asset %s is empty", name)
		}
	}
}

func TestManagedGuestOpenCodeUsesPrivateNPMPrefix(t *testing.T) {
	for _, name := range []string{"guest-prep.sh", "browser-guest-prep.sh"} {
		data, err := Read(name)
		if err != nil {
			t.Fatal(err)
		}
		script := string(data)
		for _, want := range []string{
			`npm install --global --prefix /opt/codebox/opencode "@opencode/cli@${CODEBOX_OPENCODE_VERSION}"`,
			`ln -sf /opt/codebox/opencode/bin/opencode /usr/local/bin/opencode`,
			`test "$(opencode --version)" = "opencode v${CODEBOX_OPENCODE_VERSION}"`,
		} {
			// The browser script uses the same expansion without braces at this assertion.
			if strings.Contains(want, `test `) && name == "browser-guest-prep.sh" {
				want = `test "$(opencode --version)" = "opencode v$CODEBOX_OPENCODE_VERSION"`
			}
			if !strings.Contains(script, want) {
				t.Errorf("%s missing namespace-safe pinned v2 install: %s", name, want)
			}
		}
		if strings.Contains(script, "npm install --global --force") {
			t.Fatalf("%s must not force overwrite another package's bin", name)
		}
	}
}

func TestReadRejectsUnknownAsset(t *testing.T) {
	if _, err := Read("unknown"); err == nil {
		t.Fatal("expected an error for an unknown asset")
	}
}

// TestGuestPrepMessagesAreEnglish pins the user-facing prose of the guest
// provisioning scripts. Their output surfaces in provisioning logs, so it must
// stay English; identifiers, commands, paths and environment variable names are
// deliberately preserved verbatim.
func TestGuestPrepMessagesAreEnglish(t *testing.T) {
	want := map[string][]string{
		"guest-prep.sh": {
			`codebox: installing system packages with apk...`,
			`codebox: installing OpenCode ${CODEBOX_OPENCODE_VERSION} with npm...`,
		},
		"agentvm-base-prep.sh": {
			`codebox: installing base packages...`,
			`codebox: installing Node.js ${NODE_MAJOR}...`,
			`codebox: installing OpenCode...`,
			`codebox: OpenCode did not install to \$HOME/.opencode/bin/opencode`,
			`codebox: opencode is not resolvable on the system PATH after install`,
			`codebox: base template provisioning complete.`,
		},
		"pi-guest-prep.sh": {
			`pi-guest-prep: HOME is not set in the guest`,
			`pi-guest-prep: managed Pi configuration is missing from the guest environment`,
			`pi-guest-prep: managed Pi configuration fingerprint is missing from the guest environment`,
		},
		"browser-guest-prep.sh": {
			`Chromium is not qualified for $(uname -m)`,
			`Node.js ${CODEBOX_NODE_VERSION} is not qualified for $(uname -m)`,
		},
	}
	// The French wording these messages replaced must not come back.
	french := []string{
		"codebox :",
		"pi-guest-prep :",
		"installation des paquets",
		"installation d'OpenCode",
		"n'a pas été installé dans",
		"est introuvable dans le PATH",
		"provisioning du template de base terminé",
		"la variable HOME n'est pas définie",
		"est absente de l'environnement",
		"est absent de l'environnement",
		"n'est pas qualifié pour",
		"mise à jour des index apt",
		"téléchargement de Node.js",
		"installation des MCP navigateur",
		"écriture de la configuration Pi",
	}

	for name, snippets := range want {
		data, err := Read(name)
		if err != nil {
			t.Fatalf("Read(%q): %v", name, err)
		}
		script := string(data)
		for _, snippet := range snippets {
			if !strings.Contains(script, snippet) {
				t.Errorf("%s missing English user-facing message: %s", name, snippet)
			}
		}
		for _, snippet := range french {
			if strings.Contains(script, snippet) {
				t.Errorf("%s still contains French user-facing prose: %s", name, snippet)
			}
		}
	}
}
