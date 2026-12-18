# Changelog

## 0.1.0 (2026-12-18)


### ⚠ BREAKING CHANGES

* remove agent-vm runtime and plaintext guest credential transport

### Features

* **config,cli:** add v3/v9 plugin config schema, declarative wizard renderer, and plugins command ([0dcfe0e](https://github.com/shangrila-labs/codebox/commit/0dcfe0e9ffd30769e93d80da9ba7386f167d78ca))
* **i18n:** add embedded EN/FR TOML catalogs to all 13 plugins ([e76ac8e](https://github.com/shangrila-labs/codebox/commit/e76ac8e595991b20787184fa103774fe9759c1d6))
* **i18n:** add shared packages/i18n module, locale resolution, and config lang ([e910276](https://github.com/shangrila-labs/codebox/commit/e910276fef21235b94e647c4dc3978e1add1cce4))
* **i18n:** add ui18n catalogs for CLI commands, diagnostics, and status output ([b66d4fe](https://github.com/shangrila-labs/codebox/commit/b66d4fef68cd1d2292ac8757397a029543ffe392))
* **i18n:** localize interactive wizards, Huh UI, and PTY flows to EN/FR ([3b95210](https://github.com/shangrila-labs/codebox/commit/3b9521069f5218a63ecd3af08c486ba5e879bba7))
* **i18n:** localize interactive wizards, Huh UI, and PTY flows to EN/FR ([0b3af43](https://github.com/shangrila-labs/codebox/commit/0b3af43dff911d9845af62b26c7f04f8dd2b75ce))


### Bug Fixes

* **agents:** make ACP output writes cancellation-aware and sync plugin version pins in release updater ([ed46047](https://github.com/shangrila-labs/codebox/commit/ed46047a005fcafdb6bfb397effa5a46ec89e289))
* **agentvm:** enforce managed vmName prefix and unify revocation provenance key ([d9b5196](https://github.com/shangrila-labs/codebox/commit/d9b519605e8e87189534e4ae7dbc93b1264a2d2b))
* **agentvm:** mark untracked existing VM provenance pending until cold-boot env delivery completes ([47a734e](https://github.com/shangrila-labs/codebox/commit/47a734e945a5d1427b9cbbd7e6d99cb0c4fd388c))
* **cli:** address PR [#9](https://github.com/shangrila-labs/codebox/issues/9) review findings and cross-OS test isolation ([121f3aa](https://github.com/shangrila-labs/codebox/commit/121f3aa629457abf65e3e80cb724794ca976eef3))
* **cli:** address PR [#9](https://github.com/shangrila-labs/codebox/issues/9) round-3 findings and Windows credential-manager mapping ([43e772c](https://github.com/shangrila-labs/codebox/commit/43e772cef18fe5caeb1aed0b891cdb37356a1c43))
* **cli:** bind project host approval to provider instance and preserve multi-instance init settings ([de98516](https://github.com/shangrila-labs/codebox/commit/de9851676863b7b96ae106c36bf1e873b335ed51))
* **cli:** forward --credential-store through offerProjectInit and combinedFirstRun ([57f7f1f](https://github.com/shangrila-labs/codebox/commit/57f7f1fdf1e0c0b9e3b62d010e9a248ccfbcbfa5))
* **cli:** forward models credential store, preserve plugin config on init replace, and honor CODEBOX_SECRET_SOURCE ([1d286f1](https://github.com/shangrila-labs/codebox/commit/1d286f1599be587510d6fa815896aaa3964f5543))
* **cli:** persist custom binding IDs, launch credential store, empty port overrides, and protocol validation ([0b44492](https://github.com/shangrila-labs/codebox/commit/0b4449288537f0f3497d525d17bedce75fc5a894))
* **cli:** pre-resolve UI locale before parsing CLI arguments ([37c2564](https://github.com/shangrila-labs/codebox/commit/37c2564eceefb6bb81d5a6aec8bf02ed35231f20))
* **cli:** preserve provider instance IDs in setup model picker and first-run model resolution ([49e10f0](https://github.com/shangrila-labs/codebox/commit/49e10f0026474b8781ea98f1265af99b5ec02461))
* **cli:** unregister removed custom providers on refresh, forward all local ports, and preserve setup instances ([a2ec42a](https://github.com/shangrila-labs/codebox/commit/a2ec42aecb259fc4a21514a249d9088110a7a580))
* **cli:** validate instance-qualified models against their own catalogue ([b4ac58f](https://github.com/shangrila-labs/codebox/commit/b4ac58f1069e1c95302643cd022190e6bef9390b))
* **core:** address Codex review findings on recovery bindings, Chromium launch, and deferred config validation ([ef8868d](https://github.com/shangrila-labs/codebox/commit/ef8868d19002f7dd8a6c8c42fc154bc616ec02dd))
* **core:** harden Microsandbox doctor trust check and preserve legacy lifecycle paths ([cc2ac30](https://github.com/shangrila-labs/codebox/commit/cc2ac3025fe703ad7ba9f9a7987d350aff0db98f))
* **doctor:** probe configured OpenAI-compatible provider destination and validate credential refs ([5796d45](https://github.com/shangrila-labs/codebox/commit/5796d45deef087f717d8f609849569b0e7072ec0))
* **guest:** override minimatch to ^11.0.10 in standard guest lockfile ([7f0d93a](https://github.com/shangrila-labs/codebox/commit/7f0d93a5ed5792746461f7c71f8baad84470dd76))
* **i18n:** fail closed on invalid saved language at startup and parse templates with built-ins ([acc24e1](https://github.com/shangrila-labs/codebox/commit/acc24e11808674849ceb33c97ea1180d25de3595))
* **i18n:** keep Layer 1 CLI messages French and preserve active locale in nested runtime resolution ([7bf4123](https://github.com/shangrila-labs/codebox/commit/7bf412300e613813dfe20c5dade2bb2089233a8f))
* **microsandbox:** verify persisted backend port and preserve untracked Start provenance ([a0bda82](https://github.com/shangrila-labs/codebox/commit/a0bda825ec9bff04d0497320f31d720c75d4493c))
* **modelref:** preserve verbatim wire model IDs and isolate Windows auth remove test ([b4df2da](https://github.com/shangrila-labs/codebox/commit/b4df2dae33f79a5dba367da0ef3e37b681673525))
* **provider:** bind project approval to credential identity, scope cache keys, and preserve escaped URL paths ([c19d59f](https://github.com/shangrila-labs/codebox/commit/c19d59fef649d485231ef2553d3a8d2d54b23084))
* **provider:** harden catalogue credential destination, align OpenAI defaults, and keep legacy plaintext guard ([a11c395](https://github.com/shangrila-labs/codebox/commit/a11c39504a544446d0de3e94a28a9f22da7346a9))
* **qualif:** harden dual-pass harness assertions, clean-tree check, and failure diagnostics ([d4b8500](https://github.com/shangrila-labs/codebox/commit/d4b8500494db55f342cda3dcaffbe1ca4244b524))
* **qualif:** make guest agent and workspace assertions fatal in dual-pass harness ([0a53dc6](https://github.com/shangrila-labs/codebox/commit/0a53dc6adfeefcdf7099d19416f16f8b4fb12d2c))
* **qualif:** validate setup doctor reports, plugins JSON, and retired error text ([73b286b](https://github.com/shangrila-labs/codebox/commit/73b286be1716e0883312a205de6f73456964e0f9))
* **rtutil:** union retained legacy bindings with matching structured records in EvaluateBoundEntry ([484b3c3](https://github.com/shangrila-labs/codebox/commit/484b3c35845ee919e16cc767cc515ce712588626))
* **runtime:** harden agent-vm Debian prep/provenance and microsandbox legacy/create replay ([db15a66](https://github.com/shangrila-labs/codebox/commit/db15a663779639c992a36ddfeb34f8dc5e7426d0))
* **runtime:** harden reconcile state, multi-port egress, backend port, and Windows perms ([01d4b9b](https://github.com/shangrila-labs/codebox/commit/01d4b9b83ce623b3e24496274bf98f4fc92fe867))
* **runtime:** harden revocation provenance, restart cleanup, instance-provider fallback, and stop inspection ([f47d29d](https://github.com/shangrila-labs/codebox/commit/f47d29d76c81d3c3aa6e4362e6d38153ec73186f))
* **runtime:** persist provenance pre-delivery, restore msb installer, and inspect start script ([6a29bbb](https://github.com/shangrila-labs/codebox/commit/6a29bbb9f0dcf95f2cee3cc9bfd4f23922aa1899))
* **runtime:** scrub absent built-in secrets, migrate legacy harness, and add per-instance lock ([cfb3517](https://github.com/shangrila-labs/codebox/commit/cfb35173d8e138a0ac06a52c1320e2a3704c8c58))
* **security:** fail closed on unknown revocation provenance and require mounted workspace scan gate ([ca0c4ae](https://github.com/shangrila-labs/codebox/commit/ca0c4ae3502b0a4ac833c92a6142e69fe8a3b189))
* **setup:** keep legacy store entries out of explicit credentialRef and use Chat Completions-compatible OpenAI defaults ([1f9a55f](https://github.com/shangrila-labs/codebox/commit/1f9a55f2519716c9d8be7dff0b9163e8439406fd))
* **setup:** preserve provider instance prefixes in line-mode model defaults ([9e38303](https://github.com/shangrila-labs/codebox/commit/9e383033916f6808786182d25a5c405ea2ea8fe1))
* **test:** drain stdout pipe concurrently in captureRunOutput on Windows ([09f23ac](https://github.com/shangrila-labs/codebox/commit/09f23aca80707c58c9067846805b6dd37c6e47ac))
* **wizard:** preserve shared line-mode readers and existing select values ([a294da3](https://github.com/shangrila-labs/codebox/commit/a294da3f27844920639f1dad8587b120dc6ec873))
* **wizards:** preserve unprompted config, clear on plugin switch, load custom catalogues via ListModels, and fix Windows agent-vm checks ([51e0845](https://github.com/shangrila-labs/codebox/commit/51e084510c8304a96a753505ed618d8a6f4bfa7a))


### Miscellaneous Chores

* **deps:** update Pi to v1.9.0, OpenCode to v2.5.1, and guest image sync ([806df15](https://github.com/shangrila-labs/codebox/commit/806df15b7d3c22b18a9cad758de48a6b30b64b24))
* **deps:** update Pi to v1.9.0, OpenCode to v2.5.1, and prebaked guest images ([1f55c4b](https://github.com/shangrila-labs/codebox/commit/1f55c4b1eb0b6f3ee23cb7a02b7faeeba8f80565))
* **guest:** pin prebaked shangrila-labs guest image digests for Pi 1.9.0 and OpenCode 2.5.1 ([ec78be2](https://github.com/shangrila-labs/codebox/commit/ec78be225b551ba7d051647f5326bab76d466351))
* **guest:** pin refreshed shangrila-labs guest image digests ([87a6932](https://github.com/shangrila-labs/codebox/commit/87a6932ea619c66a63dc8feeaaf2acc79717eea8))
* **qualif:** record 5de6e89 dual-pass evidence and add qualification skill ([2d49711](https://github.com/shangrila-labs/codebox/commit/2d4971184c04845ba185969b3cb10b075bcb8b90))
* **qualif:** record 5de6e89 dual-pass evidence and add qualification skill ([8476e30](https://github.com/shangrila-labs/codebox/commit/8476e30e2a1500a9ac41e75cc571a98a456628fe))


### Code Refactoring

* remove agent-vm runtime and plaintext guest credential transport ([f33bf7d](https://github.com/shangrila-labs/codebox/commit/f33bf7d266e752053f153fb4a2fb72efc495a535)), closes [#32](https://github.com/shangrila-labs/codebox/issues/32)
