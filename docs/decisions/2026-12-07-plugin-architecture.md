# Architecture à plugins en quatre axes et rupture propre v3/v9

Date : 2026-12-07.

> **Note (2026-12-13)** : les parties relatives au runtime `agent-vm` et au transport des identifiants en clair sont remplacées par [2026-12-13-retire-agent-vm](2026-12-13-retire-agent-vm.md).

## Contexte

Au fil des livraisons (Microsandbox, `agent-vm`, OpenCode, Pi, Mistral AI, serveur local, trousseaux natifs et passerelle de secrets), les règles spécifiques à chaque composant s'étaient dispersées dans `internal/codebox` et `cmd/codebox` : drapeaux booléens par runtime (`--microsandbox`, `--agent-vm`), noms codés en dur (`--harness`, `RUNTIME`, `ISOLATION`, `CODEBOX_HARNESS`), et cas particuliers hérités de l'intégration historique « Albert ».

Cette structure couplait l'ajout d'un runtime, d'un agent de code, d'une plateforme d'inférence ou d'un magasin de secrets à des modifications transversales de la CLI, de l'assistant et des politiques de sécurité, tout en empêchant la composition sélective à la compilation ou à l'exécution.

## Décision

`codebox` adopte une architecture à **plugins Go en processus** (sans chargement dynamique de bibliothèques partagées ni RPC hors processus), organisée autour de quatre axes indépendants reliés par un noyau fail-closed :

```text
cmd/codebox (composition + registre compilé)
  └─ internal/core (politiques, résolution de config, orchestration, ACP, trust, révocation)
       └─ internal/plugin (contrats typés, Registry déterministe, ValidateCompatibility)
            └─ internal/plugins/{runtime,agent,provider,secrets}/*
```

### Quatre axes et implémentations intégrées

| Axe | Contrat Go | Plugins intégrés | Tags d'exclusion (`-tags`) |
|---|---|---|---|
| Runtime de sandbox | `RuntimePlugin` | `microsandbox` (défaut), `agent-vm` (`!windows`) | `no_microsandbox`, `no_agentvm` |
| Agent de code | `AgentPlugin` | `opencode` (défaut), `pi` | `no_opencode`, `no_pi` |
| Fournisseur d'inférence | `ProviderPlugin` | `openai-compatible` (défaut), `mistral`, `local` | `no_openaicompat`, `no_mistral`, `no_local` |
| Identifiants & secrets projet | `CredentialStorePlugin`, `ProjectSecretSourcePlugin` | `keychain` (`darwin`), `secret-service` (`linux`), `wincred` (`windows`), `file` ; sources `local`, `gateway` | `no_keychain_store`, `no_secretservice_store`, `no_wincred_store`, `no_file_store`, `no_local_secrets`, `no_gateway_secrets` |

Chaque plugin s'enregistre via un fichier `cmd/codebox/register_<axe>_<id>.go` gardé par `//go:build !no_<plugin>`. Le registre (`*plugin.Registry`) est déterministe (tri par identifiant, plateforme vérifiée par `SupportsPlatform`) et inspectable à l'exécution par `codebox plugins` et `codebox plugins --json`.

### Renommage « Albert » → `openai-compatible` et représentation intermédiaire

L'identifiant spécifique `albert` et la variable `ALBERT_API_KEY` sont remplacés par le fournisseur générique `openai-compatible` et `OPENAI_COMPATIBLE_API_KEY`. Les fournisseurs produisent une représentation intermédiaire neutre (`plugin.InferenceEndpoint`, protocoles typés) que chaque agent traduit vers son propre format invité (`OPENCODE_CONFIG_CONTENT` pour OpenCode, `~/.pi/agent/models.json` pour Pi), sans cas particulier de modèle nu : toutes les références de modèle persistées suivent la forme canonique `<fournisseur>/<modèle>`.

### Matrice de négociation de capacités

Avant toute écriture de manifeste ou démarrage, `plugin.ValidateCompatibility` vérifie de manière homogène la combinaison `Runtime × Agent × Fournisseurs × Mode` :

- isolation `backend` refusée si l'agent exige `full` (`RequiresFullIsolation`, ex. Pi) ou si le runtime ne prend pas en charge le mode backend ;
- `codebox acp` exige `isolation=full`, `SupportsNonTTYStream` côté runtime et `SupportsACP` côté agent ;
- connecteurs MCP distants (`SupportsRemoteMCP`) et profil navigateur (`SupportsBrowserMCP` côté agent + `SupportsBrowserImage` côté runtime) ;
- redirections de ports (`SupportsPortForward`), politique réseau `--network registries|open` (`SupportsEgressPolicy`), accès loopback hôte pour un fournisseur `local` (`SupportsHostLoopback`) ;
- compatibilité de protocole entre chaque fournisseur et l'agent (`SupportsProtocol`), et rejet des modèles dont les appels d'outils en streaming sont instables lorsque l'agent l'exige (`RequiresReliableToolStream`) ;
- unicité des instances de fournisseurs et disjonction stricte des hôtes autorisés par clé ;
- acquittement explicite `--acknowledge-guest-credentials` lorsque le runtime transporte les identifiants en clair (`SecretTransportPlaintext`).

### Surface CLI, variables `CODEBOX_*` et schémas v3/v9

- **Sélection par identifiant de plugin** : `--runtime <id>`, `--agent <id>`, `--credential-store <id>`, soutenus par `CODEBOX_RUNTIME`, `CODEBOX_AGENT`, `CODEBOX_CREDENTIAL_STORE`, `CODEBOX_SECRET_SOURCE`, `CODEBOX_ISOLATION`, `CODEBOX_NETWORK` et `CODEBOX_MODEL`.
- **Schémas stricts en rupture propre** :
  - `~/.config/codebox/settings.json` passe en **`schemaVersion: 3`** (`credentialStore`, `defaults.{runtime,agent,isolation,model}`, `providers`, `models`, `providerModelIDs`, `git`, `stats`) ;
  - `.codebox/project.json` passe en **`schemaVersion: 9`** (`runtime.{id,config}`, `agent.{id,config}`, `isolation`, `providers`, `model`, `models`, `mcp`, `skills`, `skillsLocalOnly`, `dependencySetId`, `secrets.{source,config,bindings}`).
- **Résolution unifiée** : `core.ConfigResolver` applique la précédence `flag > env CODEBOX_* > manifeste projet > réglages utilisateur > défauts` et alimente `codebox config explain`.

## Frontière de confiance

Le découplage par plugins ne délègue **aucune** décision de sécurité aux plugins :

- **Noyau fail-closed.** Le contrôle de compatibilité, le refus des clés à allure de secret dans les JSON (`CheckNoSecretFields`), le filtrage de transfert du workspace scellé, la politique réseau sortante, la médiation ACP et le contrôle d'approbation par empreinte de contenu restent dans `internal/core` et `internal/plugin`.
- **Aucune valeur secrète dans les configurations.** Les configurations propres aux plugins (`PluginRef.Config`, `ProviderInstanceConfig.Config`, `ProjectSecretsConfig.Config`) sont inspectées récursivement pour interdire toute clé secrète ; seules les références `<kind>:<host>` sont persistées.
- **Liaisons et révocation.** Les hôtes autorisés restent disjoints entre clés d'inférence. Une source de secrets projet déclarée dans `.codebox/project.json` mais absente ou exclue à la compilation échoue fermé (`ErrSecretSourceUnconfigured`). La révocation en deux phases (`core.Revoker`) vérifie l'état des instances avant suppression du magasin.
- **Aucun code externe chargé à l'exécution.** Tous les plugins sont compilés dans le binaire signé ; l'absence d'extension dynamique élimine toute surface de chargement de module tiers depuis le workspace ou le poste.

## Rupture propre et limites

- **Aucune migration silencieuse.** Les anciens fichiers `settings.json` (v1–v2) et `.codebox/project.json` (v1–v8) sont refusés explicitement avec l'instruction de relancer `codebox setup` ou `codebox init --replace`. Les anciens drapeaux (`--microsandbox`, `--agent-vm`, `--harness`) échouent avec le code 2 en indiquant l'option de remplacement, et les variables legacy (`RUNTIME`, `ISOLATION`, `PROJECT_DIR`, `CODEBOX_HARNESS`, `CODEBOX_NETWORK_MODE`) ne sont plus lues.
- **Qualification native distincte.** La compilation avec ou sans tags `-tags no_*`, les tests unitaires et les parcours PTY en CI valident les contrats et l'orchestration hôte, mais ne qualifient pas le démarrage réel d'une microVM sur hyperviseur natif (macOS `Hypervisor.framework`, Linux `/dev/kvm`, Windows WHP) ; celui-ci relève toujours du protocole [qualification-beta.md](../qualification-beta.md).
