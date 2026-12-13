# Retrait du runtime `agent-vm` et du transport des identifiants en clair

Date : 2026-12-13. Issue : [#32](https://github.com/kaaloo/codebox/issues/32).

## Contexte

Le runtime `agent-vm` (basé sur Lima / `limactl`) avait été conservé comme alternative sur Linux et macOS, mais cumulait trois limites structurelles :

- **Transport des identifiants en clair dans l'invité** : contrairement au proxy de substitution Microsandbox, `agent-vm` déposait les clés API en clair dans la machine invitée (`SecretTransportPlaintext`), ce qui obligeait à bloquer la révocation d'identifiants tant qu'une instance tournait.
- **Drapeau d'acquittement dédié** : l'utilisation de ce transport dégradé imposait l'option explicite `--acknowledge-guest-credentials` dans la CLI, la matrice de compatibilité et les flux de configuration.
- **Charge de maintenance Lima** : le module `plugins/runtime/agentvm`, ses gabarits Lima, son script de préparation invité (`agentvm-base-prep.sh`), son tag de compilation `no_agentvm` et ses preuves de qualification dédiées entretenaient une deuxième pile de virtualisation à maintenir et qualifier.

## Décision

- **Suppression du runtime et du transport en clair** : le module `plugins/runtime/agentvm`, l'enregistrement `register_runtime_agentvm.go`, le tag `-tags no_agentvm`, le script `agentvm-base-prep.sh`, le drapeau `--acknowledge-guest-credentials` et la constante `SecretTransportPlaintext` sont supprimés.
- **Contrat de plugin strictement par proxy** : le registre de plugins (`packages/plugins`) et le validateur de compatibilité (`ValidateCompatibility`) n'acceptent désormais que le transport des identifiants par proxy (`SecretTransportProxy`).
- **Échec fermé sans migration silencieuse** : toute configuration ou invocation existante référençant `agent-vm` — `runtime.id: "agent-vm"` dans `.codebox/project.json` ou `~/.config/codebox/settings.json`, variable d'environnement `CODEBOX_RUNTIME=agent-vm`, ou option CLI `--runtime agent-vm` — échoue explicitement avec un message d'erreur actionnable indiquant `microsandbox` (code de sortie `2` pour le drapeau CLI). Aucune migration silencieuse n'est effectuée.

## Conséquences

- **Un seul runtime sur toutes les plateformes** : Linux, macOS et Windows utilisent tous Microsandbox.
- **Révocation jamais bloquée** : aucun runtime ne détenant plus d'identifiants en clair dans l'invité, la révocation d'identifiants n'est plus jamais bloquée par un runtime actif.
- **Compilations pur Go (`-tags no_microsandbox`)** : exclure Microsandbox produit désormais un binaire qui n'enregistre aucun runtime (ce qui reste utilisable pour valider la compilation `CGO_ENABLED=0` et les commandes sans runtime).
- **Qualification microVM native non rejouée** : ce retrait supprimant un runtime séparé sans modifier le chemin d'exécution Microsandbox, la qualification native sur hyperviseur (`docs/qualification-beta.md`) n'est pas rejouée pour ce changement.

## Décisions partiellement remplacées

Cette décision remplace les parties relatives au runtime `agent-vm` et au transport des identifiants en clair dans les décisions historiques suivantes :

- [2026-09-24-microsandbox-credential-transport](2026-09-24-microsandbox-credential-transport.md)
- [2026-10-27-multi-platform-inference](2026-10-27-multi-platform-inference.md)
- [2026-11-09-pi-harness](2026-11-09-pi-harness.md)
- [2026-11-20-acp-ide](2026-11-20-acp-ide.md)
- [2026-11-20-provider-project-credentials](2026-11-20-provider-project-credentials.md)
- [2026-12-07-plugin-architecture](2026-12-07-plugin-architecture.md)
- [2026-12-10-monorepo-plugin-modules](2026-12-10-monorepo-plugin-modules.md)
