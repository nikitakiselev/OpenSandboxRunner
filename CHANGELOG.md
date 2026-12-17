# Changelog

## [0.4.0](https://github.com/nikitakiselev/OpenSandboxRunner/compare/v0.3.0...v0.4.0) (2026-12-17)


### Features

* **snx:** expose active port publications to Git hooks ([c08be38](https://github.com/nikitakiselev/OpenSandboxRunner/commit/c08be38962fddc154071b849f29e08be80a487c6))
* wait for sandbox or commit readiness ([#11](https://github.com/nikitakiselev/OpenSandboxRunner/issues/11)) ([3929d3f](https://github.com/nikitakiselev/OpenSandboxRunner/commit/3929d3f9dd6c7bb3081ff8693715a35279fe91b5))

## [0.3.0](https://github.com/nikitakiselev/OpenSandboxRunner/compare/v0.2.0...v0.3.0) (2026-12-14)


### Features

* add snc CLI and verify API parity ([#7](https://github.com/nikitakiselev/OpenSandboxRunner/issues/7)) ([95b32ed](https://github.com/nikitakiselev/OpenSandboxRunner/commit/95b32ed774ca6201d0d142b128383a8f057ea582))

## [0.2.0](https://github.com/nikitakiselev/OpenSandboxRunner/compare/v0.1.0...v0.2.0) (2026-12-13)


### Features

* update installed amd64 runners in place ([7a4ef3b](https://github.com/nikitakiselev/OpenSandboxRunner/commit/7a4ef3b844ad361fb2f6e2e44dfd1cd22d6a316d))


### Bug fixes

* install the latest published runner binary ([8cfcf49](https://github.com/nikitakiselev/OpenSandboxRunner/commit/8cfcf4914c37661e77e4f6d62913f7c676e7c128))

## 0.1.0 (2026-12-13)


### Features

* **api:** expose matching HTTP and MCP contracts ([1c08863](https://github.com/nikitakiselev/OpenSandboxRunner/commit/1c0886332d342925cf4eac482fbad991c0f95691))
* **daemon:** serve SNX under systemd on a configured LAN address ([21ae7ed](https://github.com/nikitakiselev/OpenSandboxRunner/commit/21ae7ed88d664eeb4c2cbb4142ea54ca7ba22463))
* **exec:** persist process output and guard uncertain operations ([7f02ca3](https://github.com/nikitakiselev/OpenSandboxRunner/commit/7f02ca32e491bb39da48ac738460ee305ea061cc))
* **files:** stream atomic transfers inside the guest ([92ebde9](https://github.com/nikitakiselev/OpenSandboxRunner/commit/92ebde9b56d5f8eb732bb9a5efd7f1a3d0675334))
* **git:** accept main and recover pending deliveries ([4d10328](https://github.com/nikitakiselev/OpenSandboxRunner/commit/4d103280b9fdccedddee2a7f4b74736fa04bbb5a))
* **incus:** provision isolated local containers ([8e389c6](https://github.com/nikitakiselev/OpenSandboxRunner/commit/8e389c657e9922cc5475f6763cd92acf5a606db0))
* **lifecycle:** reconcile ownership and retry expired deletions ([2d0c600](https://github.com/nikitakiselev/OpenSandboxRunner/commit/2d0c6001c7a38786a94b66790c7742ea68274f11))
* **network:** reserve and restore named Incus proxies ([d55051b](https://github.com/nikitakiselev/OpenSandboxRunner/commit/d55051b15230d9bc02ab013f3456d5e294c56315))
* **store:** reserve sandbox capacity atomically ([751e9a1](https://github.com/nikitakiselev/OpenSandboxRunner/commit/751e9a1cd2fcb2c52456a32d18645349ab635eab))
* **workspace:** activate verified trees and journal image hooks ([3c3725e](https://github.com/nikitakiselev/OpenSandboxRunner/commit/3c3725ebe336431a2bef2a75dd6f7cc0ced2b05c))


### Bug fixes

* **api:** propagate late failures on oversized MCP downloads ([a54b31d](https://github.com/nikitakiselev/OpenSandboxRunner/commit/a54b31de5c94e90b733dfa880c246b4b77015e10))
* **docs:** make SNX host maintenance steps safe ([8420634](https://github.com/nikitakiselev/OpenSandboxRunner/commit/842063445d9eb8200ea0563cc28263d2a0fdaf34))
* **docs:** verify isolation targets and specify forwarding rule removal ([dce4116](https://github.com/nikitakiselev/OpenSandboxRunner/commit/dce41168545f83dfe394b379e13423ee591dac8b))
* **exec:** drain buffered output before closing stopped executions ([ebbd235](https://github.com/nikitakiselev/OpenSandboxRunner/commit/ebbd235f9ed1a9fa4f57359ac7bd76c124a7e053))
* **exec:** report Incus connection failures and preserve split UTF-8 output ([03f3f39](https://github.com/nikitakiselev/OpenSandboxRunner/commit/03f3f39f6f68985f6b16c2134e0b60fc9c25ca73))
* **git:** retain queued checkouts and retry ref reconciliation under claim ([93ec767](https://github.com/nikitakiselev/OpenSandboxRunner/commit/93ec767013f9112869d1c97c57c7a892832eb85a))
* **incus:** enforce saved limits and bound readiness checks ([464cfcb](https://github.com/nikitakiselev/OpenSandboxRunner/commit/464cfcbaff42b3dd5dcb288b73783265525122d9))
* **network:** finish proxy cleanup before restarting sandboxes ([71ebbdc](https://github.com/nikitakiselev/OpenSandboxRunner/commit/71ebbdc9f870a56c05051373b70294a2f2df10ed))
* **recovery:** bound startup probes and preserve live work across retries ([4bdacd1](https://github.com/nikitakiselev/OpenSandboxRunner/commit/4bdacd1c358710b9165745fe5562881f27399749))
* **workspace:** diagnose invalid hooks and confirm missing trees before retry ([d78c74b](https://github.com/nikitakiselev/OpenSandboxRunner/commit/d78c74ba72e42370a55308aafce4e45511803bf9))
* **workspace:** fence stale deliveries and resume prepared trees ([af2d6bc](https://github.com/nikitakiselev/OpenSandboxRunner/commit/af2d6bcf0bb7c1e13b2dbb2d096bfe73d0897426))
