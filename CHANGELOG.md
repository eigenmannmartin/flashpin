## [1.5.0](https://github.com/eigenmannmartin/flashpin/compare/v1.4.0...v1.5.0) (2026-12-23)

### Features

* **chart:** rework the Grafana dashboard ([7d49599](https://github.com/eigenmannmartin/flashpin/commit/7d495997ad6de6f1f5a730d54d01e31a01511ffd38bcb66e7d5017bc5b7c961c))

## [1.4.0](https://github.com/eigenmannmartin/flashpin/compare/v1.3.3...v1.4.0) (2026-12-22)

### Features

* **operator:** make the claims annotation configurable ([27bfd63](https://github.com/eigenmannmartin/flashpin/commit/27bfd63451bfca1e72eb638790ea2f064fd828089db4b2101919c1fb65d3898b))

## [1.3.3](https://github.com/eigenmannmartin/flashpin/compare/v1.3.2...v1.3.3) (2026-12-20)

### Bug Fixes

* **operator:** ignore health manager placement tasks ([6ab5e60](https://github.com/eigenmannmartin/flashpin/commit/6ab5e60a15377314cd6d00fd17cd467796a86599ad61ce0567789501fc6ca333))
* **release:** strip GitHub highlighting in website shell blocks ([a6fbac2](https://github.com/eigenmannmartin/flashpin/commit/a6fbac283bd87b77f9b4e2bd1982bff0a1e4c5fefabd0f62af5fdddd40aef836))

## [1.3.2](https://github.com/eigenmannmartin/flashpin/compare/v1.3.1...v1.3.2) (2026-12-17)

### Bug Fixes

* **deps:** bump golang.org/x/sync from 0.24.0 to 0.25.0 ([#25](https://github.com/eigenmannmartin/flashpin/issues/25)) ([5cc3bae](https://github.com/eigenmannmartin/flashpin/commit/5cc3bae3bb36175996db7e9ededc23ba08e0f8d861c766fc5e1636e3615b27a8))

## [1.3.1](https://github.com/eigenmannmartin/flashpin/compare/v1.3.0...v1.3.1) (2026-12-13)

### Bug Fixes

* **deps:** bump github.com/prometheus/client_golang ([#22](https://github.com/eigenmannmartin/flashpin/issues/22)) ([0b2e9c2](https://github.com/eigenmannmartin/flashpin/commit/0b2e9c2ee2a98ba02369bc081e7a7339ca20a7bad58bdaa4c059bdfeb91d8019))
* **deps:** bump gomodules.xyz/jsonpatch/v2 from 2.4.0 to 2.5.0 ([#23](https://github.com/eigenmannmartin/flashpin/issues/23)) ([09d688c](https://github.com/eigenmannmartin/flashpin/commit/09d688c4d751a17db784efc752eed15e929066ea6bafbeadeb2626823522c94d))
* **deps:** bump the kubernetes group across 1 directory with 3 updates ([#21](https://github.com/eigenmannmartin/flashpin/issues/21)) ([24cb877](https://github.com/eigenmannmartin/flashpin/commit/24cb877963eef8e498751db71f993ad82b6c441aca0655994b3093779a7a75d5))

## [1.3.0](https://github.com/eigenmannmartin/flashpin/compare/v1.2.0...v1.3.0) (2026-12-11)

### Features

* **operator:** add monitoring endpoint ([fadd0d5](https://github.com/eigenmannmartin/flashpin/commit/fadd0d57aeb87c56f9b905edc55c6d5dfca92798bdb095aa4113df3647b565cf))

## [1.2.0](https://github.com/eigenmannmartin/flashpin/compare/v1.1.2...v1.2.0) (2026-12-11)

### Features

* **operator:** limit pinning by volume size and free flash space ([939cc79](https://github.com/eigenmannmartin/flashpin/commit/939cc79878f73ac3c441f0e56f1c0a82ae12657e0ccf9128f3ecdb27c3fecbd4))

## [1.1.2](https://github.com/eigenmannmartin/flashpin/compare/v1.1.1...v1.1.2) (2026-12-11)

### Bug Fixes

* **operator:** add auth-check on startup ([336f4de](https://github.com/eigenmannmartin/flashpin/commit/336f4de83738298251b95e27d3b8c920a76079ab7ca3d878eb83c933f51a2a89))

## [1.1.1](https://github.com/eigenmannmartin/flashpin/compare/v1.1.0...v1.1.1) (2026-12-11)

### Bug Fixes

* **chart:** keep serving requests on shutdown ([d9a85ab](https://github.com/eigenmannmartin/flashpin/commit/d9a85abe8f69fee764d5f03d9cceb67b46052b5263ecbd881778aa913a434851))

## [1.1.0](https://github.com/eigenmannmartin/flashpin/compare/v1.0.0...v1.1.0) (2026-12-11)

### Features

* **operator:** elect a leader so several replicas can run ([87fa2d5](https://github.com/eigenmannmartin/flashpin/commit/87fa2d51664c499ea3c8598e681798c1e5c222124037431083a90cc212ba664a))

## [1.0.0](https://github.com/eigenmannmartin/flashpin/compare/v0.2.0...v1.0.0) (2026-12-10)

### ⚠ BREAKING CHANGES

* **operator:** prewarm quobyte volumes before gated pods start

### Features

* **operator:** prewarm quobyte volumes before gated pods start ([e062611](https://github.com/eigenmannmartin/flashpin/commit/e062611e6983da5008d94ddc4576887435c504c3bb6b6841244e60b694c8925a))

## [0.2.0](https://github.com/eigenmannmartin/flashpin/compare/v0.1.0...v0.2.0) (2026-12-09)

### Features

* **operator:** add webhook that gates pods listing claims ([66e04d5](https://github.com/eigenmannmartin/flashpin/commit/66e04d536ee602b1804a23eebaa4adb904c739bea3c70d3c66f5bec43b0d6bc8))

## [0.1.0](https://github.com/eigenmannmartin/flashpin/compare/v0.0.0...v0.1.0) (2026-12-09)

### Features

* **chart:** add helm chart and skaffold dev loop ([2146c13](https://github.com/eigenmannmartin/flashpin/commit/2146c13a1d880bbb6516f7042824d63dad8b3ebb509fb3b750c5f511f345da68))
* **operator:** add operator skeleton with FlashVolume API ([4be4efa](https://github.com/eigenmannmartin/flashpin/commit/4be4efa5ae77a63a225302fb29f960362de056ba9c475f73de4f520110528307))
