# Découpage monorepo des plugins Go (`plugins/` et `packages/plugins`)

Date : 2026-12-10.

> **Note (2026-12-13)** : les parties relatives au runtime `agent-vm` et au transport des identifiants en clair sont remplacées par [2026-12-13-retire-agent-vm](2026-12-13-retire-agent-vm.md).

## Contexte

L'[architecture à plugins en quatre axes](2026-12-07-plugin-architecture.md) a découplé les runtimes de sandbox, les agents de code, les fournisseurs d'inférence, les magasins d'identifiants et les sources de secrets derrière des contrats Go compilés dans le binaire. Toutefois, les contrats (`apps/codebox/internal/plugin`), les utilitaires partagés entre plugins (`rtutil`, `agentutil`, `openaihttp`, `storeutil`) et les 13 plugins concrets résidaient encore tous à l'intérieur du seul module Go `apps/codebox`.

Ce regroupement présentait trois limites vis-à-vis du monorepo `Moon v2 + go.work` mis en place pour `apps/` et `packages/` :

1. **Aucune frontière de module entre plugins et application** : un plugin ou une dépendance lourde (comme le SDK CGO/FFI Microsandbox) partageait le `go.mod` de `apps/codebox` avec l'ensemble des plugins pure Go et du CLI.
2. **Impossibilité de réutiliser contrats et plugins hors de `apps/codebox`** : la visibilité `internal/` de Go empêchait une autre application ou distribution personnalisée du monorepo d'importer les contrats ou des plugins individuels.
3. **Ordonnancement et cache Moon grossiers** : tout changement dans un plugin ou un utilitaire reconstruisait et re-testait le module monolithique `apps/codebox` au lieu d'isoler chaque unité dans le graphe de tâches.

## Décision

Le monorepo adopte un graphe strict à trois niveaux — `apps/*` → `plugins/*/*` → `packages/*` — en promouvant les contrats/utilitaires de plugins dans `packages/plugins` et chaque implémentation de plugin dans un module Go et projet Moon dédié sous un répertoire racine `plugins/`.

```text
codebox/
├── apps/
│   ├── codebox/                        # Racine de composition CLI (cmd/codebox/register_*.go, internal/core, internal/codebox)
│   └── codebox-server/                 # Passerelle de secrets sans état
├── packages/                           # Bibliothèques horizontales partagées
│   ├── plugins/                        # Contrats, registre, matrice de compatibilité (package `plugins`, stdlib seule)
│   │   ├── agentutil/                  # Utilitaires partagés par plugins/agent/*
│   │   ├── openaihttp/                 # Utilitaires partagés par plugins/provider/*
│   │   ├── rtutil/                     # Utilitaires partagés par plugins/runtime/*
│   │   └── storeutil/                  # Utilitaires partagés par plugins/{credential-store,secret-source}/*
│   └── secrets/                        # Contrat réseau et ACL partagé (CLI, plugin gateway, codebox-server)
├── plugins/                            # Implémentations verticales feuilles (1 module Go + 1 moon.yml par plugin)
│   ├── runtime/                        # microsandbox (seul module CGO/SDK), agentvm
│   ├── agent/                          # opencode, pi
│   ├── provider/                       # openaicompat, mistral, local
│   ├── credential-store/               # file, keychain, secretservice, wincred
│   └── secret-source/                  # local, gateway
└── e2e/
    └── codebox-server/
```

### Principes structurants

1. **Séparation racine `packages/` vs `plugins/`.** `packages/` héberge exclusivement les bibliothèques horizontales importées par plusieurs modules (`packages/plugins`, `packages/secrets`). `plugins/` héberge exclusivement les implémentations feuilles qui dépendent de `packages/*`, jamais d'une application ni d'un autre plugin, et ne sont assemblées que par une racine de composition (`apps/*`).
2. **Un module Go et un projet Moon par plugin, sur deux niveaux uniformes.** Chaque plugin réside sous `plugins/<type>/<nom>` selon les cinq interfaces Go (`runtime`, `agent`, `provider`, `credential-store`, `secret-source`). Cette profondeur uniforme permet un seul motif Moon (`plugins/*/*`), une profondeur relative uniforme pour les directives `replace` (`../../../packages/...`), des chemins d'import Go dont le dernier segment correspond au nom de package, et un identifiant Moon explicite sans collision (`plugin-<type>-<nom>`, évitant le conflit entre `provider/local` et `secret-source/local`).
3. **Un seul module `packages/plugins` sans sur-découpage.** Le package racine (`package plugins`) ne dépend que de la bibliothèque standard Go, et les quatre sous-packages utilitaires (`agentutil`, `openaihttp`, `rtutil`, `storeutil`) ne dépendent que de la stdlib, du package racine et de `golang.org/x/sys/windows` sous Windows : les regrouper dans le même module évite un second module `pluginutil` et réduit à une seule directive `replace` le `go.mod` de la majorité des plugins. Go compilant par package, l'import du package racine `packages/plugins` ne lie jamais les utilitaires.
4. **Conservation de `internal/core` dans `apps/codebox`.** Le moteur d'orchestration (`Dispatcher`, `ConfigResolver`, `Revoker`, médiation ACP, approbation) reste privé dans `apps/codebox/internal/core` tant qu'une seconde application ne le consomme pas (règle du plan de migration monorepo). Sa dépendance de production restant limitée à `packages/plugins` et à la stdlib, son extraction ultérieure vers `packages/core` restera mécanique.
5. **Isolation complète du SDK CGO Microsandbox.** Le téléchargeur et vérificateur de runtime (`msb_runtime_install.go`) rejoint `plugins/runtime/microsandbox`, faisant de ce module l'unique point d'entrée de `github.com/superradcompany/microsandbox/sdk/go` dans l'espace de travail. Exclure ce plugin (`-tags no_microsandbox`) permet alors de compiler `apps/codebox` en pur Go (`CGO_ENABLED=0`).
6. **Garde-fous mécaniques Moon et Go.**
   - `.moon/workspace.yml` active `constraints.enforceLayerRelationships: true` et `constraints.tagRelationships` (`sdk`, `shared-lib`, `plugin-runtime`, `plugin-agent`, `plugin-provider`, `plugin-credential-store`, `plugin-secret-source`, `app`, `e2e`), empêchant au niveau du graphe Moon toute dépendance `plugin -> app`, `plugin -> plugin` entre types distincts ou `shared-lib -> plugin`.
   - Les tests de garde AST Go complètent ce contrôle en interdisant tout import `plugin -> plugin` (y compris entre plugins d'un même type, Moon autorisant implicitement l'auto-tag), tout import d'un sous-package utilitaire de `packages/plugins` par `apps/codebox/internal/core`, tout import d'un utilitaire hors de son propre axe, et tout import du SDK Microsandbox hors de `plugins/runtime/microsandbox`, tout en vérifiant la cohérence de `go.work`, des `replace` locaux et des `moon.yml`.
7. **Compatibilité `go.work`, `GOWORK=off`, CI et `release-please`.**
   - Chaque module consommateur conserve des directives `replace` relatives en complément de `go.work` afin que `GOWORK=off`, OSV-Scanner et Dependabot résolvent les modules locaux sans réseau.
   - La CI découvre dynamiquement les modules depuis `go.work` et les projets depuis `moon.yml`, exécute `GOWORK=off go test -race ./...` sur les bibliothèques/plugins et exécute la suite de tests de tous les modules CLI/plugins sur les cinq cibles natives (`linux/{amd64,arm64}`, `darwin/arm64`, `windows/{amd64,arm64}`).
   - Les plugins ne sont pas versionnés ni publiés indépendamment à ce stade : `.github/release-please/codebox.config.json` suit la racine `.` avec `exclude-paths` pour les chemins propres à `codebox-server`, tout en conservant `apps/codebox/CHANGELOG.md` et les tags `codebox-vX.Y.Z` afin que les commits dans `plugins/` et `packages/` alimentent automatiquement les releases CLI.

## Frontière de confiance

Ce découpage structurel préserve intégralement les invariants de sécurité de l'[ADR plugins](2026-12-07-plugin-architecture.md) :

- **Toujours aucun chargement dynamique** : tous les plugins restent compilés dans le binaire signé via les fichiers `apps/codebox/cmd/codebox/register_*.go` gardés par `-tags !no_<plugin>`.
- **Noyau fail-closed inchangé** : la vérification de compatibilité (`ValidateCompatibility`), le refus des champs à allure de secret, la médiation ACP, le filtrage de transfert et la politique réseau restent sous le contrôle du noyau et de `packages/plugins`.
- **Épinglage et surveillance préservés** : le SDK Microsandbox reste exclu des montées automatiques isolées de Dependabot (désormais sur `/plugins/runtime/microsandbox`) et mis à jour conjointement avec les empreintes SHA-256 du runtime via `upstream-versions-watch.yml`. Les chemins des watchers OpenCode/Pi/Microsandbox et du smoke KVM (`msb-kvm-smoke.yml`) suivent les nouveaux emplacements.

## Déploiement progressif

La migration s'effectue en pile native GitHub (`gh stack`) de quatre couches indépendantes et révisables :

1. **Couche 1 (`refactor/monorepo-plugins-scaffold`)** : cet ADR, les contraintes et tags Moon v2, et la découverte dynamique des modules `go.work` / projets `moon.yml` dans `ci.yml`.
2. **Couche 2 (`refactor/extract-packages-plugins`)** : extraction de `packages/plugins` (contrats et quatre sous-packages utilitaires) et garde-fous d'import AST.
3. **Couche 3 (`refactor/extract-monorepo-plugins`)** : extraction des 13 modules `plugins/<type>/<nom>`, motif Moon `plugins/*/*`, Dependabot, watchers amont, `msb-kvm-smoke.yml`, configuration `release-please` racine avec exclusions, et documentation.
4. **Couche 4 (`refactor/isolate-microsandbox-cgo`)** : transfert de `msb_runtime_install.go` dans `plugins/runtime/microsandbox`, raccordement de `-print-msb-sdk-version` / `doctor` au hook build-taggé, mise à jour de `msb_runtime_update.py` et porte CI `CGO_ENABLED=0 -tags no_microsandbox`.
