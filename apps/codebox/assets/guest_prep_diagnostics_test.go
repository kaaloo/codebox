package assets

import (
	"strings"
	"testing"
)

func TestGuestPrepReportsInstallationStagesAndDownloads(t *testing.T) {
	cases := map[string][]string{
		"guest-prep.sh": {
			"codebox: installing system packages with apk",
			"codebox: installing OpenCode ${CODEBOX_OPENCODE_VERSION} with npm",
		},
		"pi-guest-prep.sh": {
			"codebox: installing system packages with apk",
			"codebox: installing Pi ${CODEBOX_PI_VERSION} with npm",
			"codebox: writing Pi configuration",
		},
		"browser-guest-prep.sh": {
			"codebox: updating apt indexes",
			"codebox: installing system packages and Chromium with apt",
			"codebox: downloading Node.js ${CODEBOX_NODE_VERSION}",
			"codebox: installing OpenCode ${CODEBOX_OPENCODE_VERSION} with npm",
			"codebox: installing browser MCPs with npm",
		},
	}
	for name, snippets := range cases {
		data, err := Read(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, snippet := range snippets {
			if !strings.Contains(string(data), snippet) {
				t.Errorf("%s does not report %q", name, snippet)
			}
		}
	}
}
