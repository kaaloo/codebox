# Choix de conception

- **Architecture à plugins en quatre axes.** Le runtime de sandbox (`microsandbox`, seul runtime pris en charge), les agents de code (`opencode`, `pi`), les fournisseurs d'inférence (`openai-compatible`, `mistral`, `local`) et les magasins/sources de secrets sont découplés derrière des contrats Go compilés dans le binaire (`codebox plugins`). La compatibilité entre axes est vérifiée en amont (`ValidateCompatibility`) et chaque plugin peut être exclu à la compilation par build tag (`-tags no_<plugin>`).
- **Microsandbox/full par défaut.** `codebox` sans commande lance le TUI dans la sandbox. Aucun serveur OpenCode ni port 4096 n'est publié en mode full ; le mode backend explicite utilise `opencode serve` sur 4096. Les ports de preview sont publiés à la demande sur `localhost` avec `codebox ports add` afin que plusieurs projets puissent tourner en parallèle sans conflit.
- **Un seul runtime, agents sélectionnables.** Microsandbox est le seul runtime. Un autre identifiant de runtime, passé par `--runtime`, `CODEBOX_RUNTIME` ou `runtime.id` dans la configuration, est refusé avec un message qui indique `microsandbox` ; aucune migration silencieuse n'a lieu (voir [la décision de retrait](decisions/2026-12-13-retire-agent-vm.md)). Le contrat de plugin n'accepte que le transport des identifiants par proxy. L'agent de code se choisit via `--agent <id>` ou `CODEBOX_AGENT`.
- **MicroVM nommée et persistante.** Avec Microsandbox, `codebox stop` conserve l'état inscriptible de la VM et les relances ultérieures évitent de repartir de zéro. `codebox restart` arrête puis relance la même VM ; `codebox recreate` la reconstruit explicitement.
- **Pas de démon ni de runtime conteneur.** La microVM démarre à la demande depuis l'image OCI officielle `ghcr.io/anomalyco/opencode:latest`.
- **Workspace Microsandbox isolé.** `/workspace` est un volume possédé par la sandbox ; le checkout du poste n'est jamais monté. Les fichiers traversent le filtre par défaut-deny et le retour des changements se fait par export revu.
- **Configuration OpenCode générée.** La configuration des providers d'inférence est passée inline via `OPENCODE_CONFIG_CONTENT` par le SDK ; le workspace n'est pas utilisé comme source de configuration du poste montée.
- **Permissions permissives dans le sandbox.** Le runtime sélectionné est la frontière de confinement : `edit`, `bash` et `external_directory` sont autorisés à l'intérieur.
- **ACP comme interface supplémentaire.** `codebox acp` relie le client d'éditeur à `opencode acp` dans la microVM, sans installation d'OpenCode sur le poste. Le courtier désactive les rappels fichiers/terminal/authentification du poste, remplace le `cwd` par `/workspace` et retire les racines et serveurs MCP fournis par le client. Le workspace reste isolé et le retour se fait par export relu.
- **Secrets Microsandbox.** La vraie valeur reste sur le poste : seule une valeur de substitution entre dans la microVM et le proxy réseau ne la remplace que pour l'hôte de la plateforme d'inférence configurée (par exemple `api.openai.com`, `api.mistral.ai` ou l'hôte compatible OpenAI approuvé). La clé d'inférence n'entre jamais dans la sandbox.
- **Filtre de transfert Microsandbox.** Les fichiers `.env`, les liens symboliques et les fichiers signalés par le détecteur de secrets embarqué (gitleaks pinné, fourni par codebox) sont exclus par défaut à chaque transfert et rafraîchissement ; une ré-inclusion se fait fichier par fichier.

## Documents de décision

- [D-001 : contrat de configuration et de découverte d'OpenCode](decisions/2026-09-23-opencode-configuration-contract.md)
- [D-002 : transport des identifiants Microsandbox (substitution proxy)](decisions/2026-09-24-microsandbox-credential-transport.md)
- [D-003 : capacités invité Microsandbox et comportement PTY](decisions/2026-09-24-microsandbox-guest-capabilities.md)
- [D-004 : espace de travail invité scellé (clone/instantané filtré, retour revu)](decisions/2026-09-24-sealed-workspace.md)
- [Refonte de l'UI wizard avec huh](decisions/2026-10-06-huh-wizard-ui.md)
- [ACP comme interface IDE de l'agent invité](decisions/2026-11-20-acp-ide.md)
- [Architecture à plugins en quatre axes et rupture propre v3/v9](decisions/2026-12-07-plugin-architecture.md)
- [Découpage monorepo des plugins Go (`plugins/` et `packages/plugins`)](decisions/2026-12-10-monorepo-plugin-modules.md)
- [Internationalisation (`packages/i18n`) et anglais par défaut](decisions/2026-12-11-i18n-architecture.md)
- [Retrait de l'ancien runtime VM et du transport des identifiants en clair](decisions/2026-12-13-retire-agent-vm.md)
