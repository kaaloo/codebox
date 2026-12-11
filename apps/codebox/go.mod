module github.com/etalab-ia/codebox/apps/codebox

go 1.26.7

toolchain go1.26.10

require (
	charm.land/bubbles/v2 v2.2.2
	charm.land/bubbletea/v2 v2.1.2
	charm.land/huh/v2 v2.0.3
	charm.land/lipgloss/v2 v2.1.1
	github.com/charmbracelet/x/ansi v0.11.10
	github.com/creack/pty v1.1.24
	github.com/etalab-ia/codebox/packages/i18n v0.0.0
	github.com/etalab-ia/codebox/packages/plugins v0.0.0
	github.com/etalab-ia/codebox/packages/secrets v0.0.0
	github.com/etalab-ia/codebox/plugins/agent/opencode v0.0.0
	github.com/etalab-ia/codebox/plugins/agent/pi v0.0.0
	github.com/etalab-ia/codebox/plugins/credential-store/file v0.0.0
	github.com/etalab-ia/codebox/plugins/credential-store/keychain v0.0.0
	github.com/etalab-ia/codebox/plugins/credential-store/secretservice v0.0.0
	github.com/etalab-ia/codebox/plugins/credential-store/wincred v0.0.0
	github.com/etalab-ia/codebox/plugins/provider/local v0.0.0
	github.com/etalab-ia/codebox/plugins/provider/mistral v0.0.0
	github.com/etalab-ia/codebox/plugins/provider/openaicompat v0.0.0
	github.com/etalab-ia/codebox/plugins/runtime/agentvm v0.0.0
	github.com/etalab-ia/codebox/plugins/runtime/microsandbox v0.0.0
	github.com/etalab-ia/codebox/plugins/secret-source/gateway v0.0.0
	github.com/etalab-ia/codebox/plugins/secret-source/local v0.0.0
	github.com/go-rotini/dotenv v1.0.3
	github.com/joho/godotenv v1.5.1
	github.com/mattn/go-runewidth v0.0.31
	golang.org/x/mod v0.43.0
	golang.org/x/sys v0.50.0
	golang.org/x/term v0.48.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/atotto/clipboard v0.1.4 // indirect
	github.com/catppuccin/go v0.2.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261008173134-6b8d4baf91b4 // indirect
	github.com/charmbracelet/x/exp/ordered v0.1.0 // indirect
	github.com/charmbracelet/x/exp/strings v0.0.0-20240722160745-212f7b056ed0 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mitchellh/hashstructure/v2 v2.0.2 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/nicksnyder/go-i18n/v2 v2.7.0 // indirect
	github.com/rivo/uniseg v0.4.8-0.20261110175422-3a370411ca06 // indirect
	github.com/superradcompany/microsandbox/sdk/go v0.8.4 // indirect
	github.com/superradcompany/microsandbox/sdk/go/core v0.8.4 // indirect
	github.com/xo/terminfo v1.0.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)

replace (
	github.com/etalab-ia/codebox/packages/i18n => ../../packages/i18n
	github.com/etalab-ia/codebox/packages/plugins => ../../packages/plugins
	github.com/etalab-ia/codebox/packages/secrets => ../../packages/secrets
	github.com/etalab-ia/codebox/plugins/agent/opencode => ../../plugins/agent/opencode
	github.com/etalab-ia/codebox/plugins/agent/pi => ../../plugins/agent/pi
	github.com/etalab-ia/codebox/plugins/credential-store/file => ../../plugins/credential-store/file
	github.com/etalab-ia/codebox/plugins/credential-store/keychain => ../../plugins/credential-store/keychain
	github.com/etalab-ia/codebox/plugins/credential-store/secretservice => ../../plugins/credential-store/secretservice
	github.com/etalab-ia/codebox/plugins/credential-store/wincred => ../../plugins/credential-store/wincred
	github.com/etalab-ia/codebox/plugins/provider/local => ../../plugins/provider/local
	github.com/etalab-ia/codebox/plugins/provider/mistral => ../../plugins/provider/mistral
	github.com/etalab-ia/codebox/plugins/provider/openaicompat => ../../plugins/provider/openaicompat
	github.com/etalab-ia/codebox/plugins/runtime/agentvm => ../../plugins/runtime/agentvm
	github.com/etalab-ia/codebox/plugins/runtime/microsandbox => ../../plugins/runtime/microsandbox
	github.com/etalab-ia/codebox/plugins/secret-source/gateway => ../../plugins/secret-source/gateway
	github.com/etalab-ia/codebox/plugins/secret-source/local => ../../plugins/secret-source/local
)
