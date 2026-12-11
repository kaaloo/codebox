# Internationalization (`packages/i18n`) and English Default UI

Date: 2026-12-11.

## Context

`codebox` was previously written with French UI text, errors, logs, and installer messages hardcoded inline across `apps/codebox`, `packages/plugins`, `packages/secrets`, `plugins/*/*`, `apps/codebox-server`, and `scripts/install.{sh,ps1}`.

Following the [monorepo plugin module split](2026-12-10-monorepo-plugin-modules.md) (`apps/* → plugins/*/* → packages/*`), mixing inline French UI strings with lower-level errors created three issues:

1. **No separation between UI copy and Go code**: editing or translating user-facing text required modifying Go files and test assertions across the workspace.
2. **French-only default**: English speakers could not use `codebox` in English, and low-level internal/package/server error messages were coupled to a single locale.
3. **Module isolation**: each of the 13 standalone plugins under `plugins/<kind>/<name>` owns user-facing metadata (`PluginMeta`, `FieldSpec`) and needs to ship its own translations without violating Moon layer/tag constraints or pulling UI dependencies into `packages/plugins`.

## Decision

`codebox` separates user-facing UI strings into embedded per-language TOML catalogs backed by [`nicksnyder/go-i18n/v2`](https://github.com/nicksnyder/go-i18n) and [`golang.org/x/text/language`](https://pkg.go.dev/golang.org/x/text/language), restores **English (`en`) as the default language** with **French (`fr`)** maintained at full parity, and switches non-UI lower-level errors, server internals, installers, and guest assets to English-only.

### Localization boundary

- **Localized via embedded TOML catalogs (`en` default, `fr` parity)**:
  - Interactive and user-facing CLI surfaces in `apps/codebox` (`cmd/codebox`, wizards, `usage()`, Huh keymaps and confirmations, `doctor`, `LaunchUX`, transfer summaries, status output).
  - Plugin user-facing metadata across all 13 `plugins/*/*` modules (`PluginMeta` display/description/trust notices and `FieldSpec`/`FieldOption` labels and descriptions).
- **English-only (no i18n dependency)**:
  - `packages/plugins` (root contract package remains strictly Go stdlib-only).
  - `packages/secrets` (shared wire/ACL contract and validation errors).
  - `apps/codebox-server` (JSON API error messages, structured `slog` logs, and OIDC browser callback HTML snippets).
  - Lower-level internal errors in `apps/codebox/internal/*` and `plugins/*/*`.
  - `scripts/install.sh`, `scripts/install.ps1`, and embedded guest provisioning/status-bar assets.
  - Documentation (`README.md`, `docs/*.md`) is handled in a separate docs pass.

### Shared `packages/i18n` module and per-module TOML catalogs

```text
apps/codebox (internal/ui18n/locales/active.{en,fr}.toml) ──┐
plugins/<kind>/<name> (locales/active.{en,fr}.toml)        ─┼─▶ packages/i18n (shared-lib)
```

1. **Shared library (`packages/i18n`, Moon tag `shared-lib`)**: fits [`.moon/workspace.yml`](../../.moon/workspace.yml) without changing any tag relationship (`plugin-*` and `app` already allow `shared-lib`; `packages/plugins` keeps tag `sdk` and remains stdlib-only).
2. **Per-module embedded catalogs**: each plugin module and `apps/codebox/internal/ui18n` embeds its own `locales/active.en.toml` and `locales/active.fr.toml` via `//go:embed locales/*.toml` and instantiates an isolated `*i18n.Catalog` via `i18n.MustLoad`.
   - Preserves Moon build/test cache isolation (`**/locales/**/*.toml` added to `.moon/tasks/go.yml` `fileGroups.sources`).
   - Automatically drops excluded `-tags no_<plugin>` translations from the binary.
   - Prevents cross-plugin message ID collisions.
3. **TOML key convention**: TOML files are the sole source of truth for UI copy (no inline English copy duplicated in Go structs). Catalogs use **quoted flat dotted keys** (`"meta.description" = "..."`, and `["transfer.files"]` with `one` / `other` for CLDR plural forms) so keys like `description`, `id`, or `other` never collide with `go-i18n/v2`'s reserved message metadata keys.
4. **Zero-arg plugin contracts preserved**: `packages/i18n` maintains a thread-safe atomic process-wide active locale (`SetLocale` / `ActiveLocale`, defaulting to `language.English`) set once at CLI startup, while `Catalog.For(tag)` provides an immutable goroutine-safe `*i18n.Localizer` for parallel unit tests and explicit-locale callers. All five `packages/plugins` interfaces retain zero-argument `Meta()` and `ConfigFields()`.
5. **Test-only guardrails (`packages/i18n/i18ntest`)**: kept in a separate subpackage so production binaries never link `testing`, `go/parser`, or `text/template/parse`. Provides:
   - `UseLocale` and `ClearLocaleEnv` for hermetic test isolation against ambient workstation locales.
   - `AssertCatalogParity` enforcing identical key sets, matching CLDR plural forms, matching `text/template` placeholder sets, and clean smoke rendering for both `en` and `fr` (including counts `0`, `1`, and `2` for EN vs FR plural differences).
   - `AssertKeysReferencedExist` verifying via Go AST inspection that static `.T`/`.Tf`/`.Tp` message IDs exist in `active.en.toml`.

### Locale resolution, precedence, and persistence

Effective UI language is resolved in strict precedence order:

```text
--lang flag > CODEBOX_LANG > ~/.config/codebox/settings.json ("language") > LC_ALL / LC_MESSAGES / LANG > en
```

- **Additive v3 user setting**: `UserSettings` (`~/.config/codebox/settings.json`) gains an optional `"language"` string field (`omitempty`) without bumping `schemaVersion` (remains `3`). UI language is user-scoped and never persisted in version-controlled `.codebox/project.json`.
- **Fail-closed explicit inputs**: `--lang`, `CODEBOX_LANG`, `settings.json`, and `codebox config lang` accept `"en"`, `"fr"`, and matching BCP-47/POSIX variants (`fr-CA`, `fr_FR.UTF-8`, `en-GB`), canonicalizing to `"en"` or `"fr"`, and reject unsupported languages with an explicit error.
- **Graceful ambient OS fallback**: `LC_ALL`, `LC_MESSAGES`, and `LANG` follow POSIX precedence (first non-empty wins). `C`/`POSIX` resolve to `en` (`source: os`); supported `en`/`fr` locales resolve with `source: os`; unsupported or malformed ambient OS locales fall back silently to `en` (`source: default`).
- **CLI surface**: `codebox setup` stays lean (no extra first-run prompt). Users inspect resolved language and provenance via `codebox config explain` and persist or clear their preference via `codebox config lang [en|fr|auto]`.

## Trust boundary

- **No dynamic catalog loading**: all translation files are compiled into the signed binary through `//go:embed`. Neither the workspace nor external paths on disk can inject templates or text into the CLI.
- **Non-secret configuration**: `"language"` holds only `"en"` or `"fr"` (or omitted for auto) and passes through the existing `CheckNoSecretFields` and strict `DisallowUnknownFields` validation on `settings.json`.
- **Safe runtime fallback**: missing keys at runtime fall back from `fr` to `en`, and if absent even in `en`, return the message ID without panicking; build-time tests (`i18ntest`) prevent missing or mismatched keys from shipping.

## Phased rollout (`gh stack`)

1. **Layer 1 (`feat/i18n-foundation`)**: this ADR, `packages/i18n` + `packages/i18n/i18ntest`, workspace/Moon/Dependabot wiring, locale resolution in `core.ConfigResolver`, `"language"` persistence across `core.UserSettings` and `codebox.UserSettings`, `--lang`, `CODEBOX_LANG`, `codebox config lang`, and `codebox config explain`.
2. **Layer 2 (`refactor/i18n-english-non-ui`)**: switch lower-level errors/logs in `packages/*`, `apps/codebox-server` (including OIDC HTML callbacks), `apps/codebox/internal/gatewayclient`, `apps/codebox/internal/core`, `scripts/install.{sh,ps1}`, embedded guest assets, `AGENTS.md`, and their tests to English.
3. **Layer 3 (`refactor/i18n-english-internal-codebox`)**: switch remaining lower-level internal errors in `apps/codebox/internal/codebox` (outside UI helper files) and their tests to English.
4. **Layer 4 (`feat/i18n-plugin-catalogs`)**: add `packages/i18n` and `locales/active.{en,fr}.toml` to all 13 `plugins/*/*` modules, switch plugin lower-level errors to English, and add per-plugin parity and EN/FR tests.
5. **Layer 5 (`feat/i18n-cli-commands-catalog`)**: add `apps/codebox/internal/ui18n`, localize `internal/core/dispatcher.go` status output, `internal/codebox` diagnostic/status/transfer/`LaunchUX` helpers (replacing `pluralFrench` with CLDR `ui18n.Tp`), and all non-wizard CLI subcommands (`main.go`, `usage()`, `config lang`, `auth`, `bindings`, `secrets`, `mcp`, `models`, `plugins`, `ports`, `stats`, `trust`, `update`, `workspace`, `exit_screen`, `acp`) into EN/FR TOML catalogs with parity and AST guards.
6. **Layer 6 (`feat/i18n-cli-wizards-catalog`)**: localize the interactive wizards and Huh UI (`huh_ui.go` keymaps/`huhConfirm`/bilingual yes-no, `setup.go`, `init.go`, `first_run.go`, `wizard_fields.go`, `wizard_plugins.go`, and `internal/codebox` wizard/preflight/MCP catalogue helpers), switch wizard & PTY E2E test expectations to EN default, and retire the temporary inline-French AST guard.
