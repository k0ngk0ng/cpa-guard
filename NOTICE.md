# Third-party notices

The masking rules, false-positive filters, JSON traversal, placeholder restoration and streaming writer in `internal/magpie/redact`, shared helpers in `internal/magpie/lazyre`, cache and scheduler in `internal/magpie/pii`, and AstrLink Guard inference in `internal/mask/guard` are derived from [Magpie](https://github.com/yetone/magpie/tree/609e483ffcad985a6da6674ba3574c87e0ca1489), copyright 2026 yetone, under the [MIT license](licenses/magpie-MIT.txt). The inference engine includes the ONNX reader, quantized BERT classifier, SentencePiece tokenizer, BIO decoder, amd64 SSE2/AVX2 and arm64 NEON kernels, and optional CoreML backend. Source hashes and integration adaptations are recorded in `internal/magpie/UPSTREAM.json`. cpa-guard adds per-credential engine state, environment configuration, transport integration and verified model assets.

Runtime dependencies include [BurntSushi/toml](https://github.com/BurntSushi/toml) under [MIT](licenses/toml-MIT.txt), [clipperhouse/uax29](https://github.com/clipperhouse/uax29) under [MIT](licenses/uax29-MIT.txt), [clipperhouse/stringish](https://github.com/clipperhouse/stringish) under [MIT](licenses/stringish-MIT.txt), its UTF-8 helpers under [BSD-3-Clause](licenses/stringish-utf8-BSD.txt), and Go extensions [x/net](https://pkg.go.dev/golang.org/x/net) and [x/sys](https://pkg.go.dev/golang.org/x/sys) under [BSD-3-Clause](licenses/go-x-net-BSD.txt).

Guard uses [klauspost/compress](https://github.com/klauspost/compress) under [BSD-3-Clause](licenses/klauspost-compress-BSD.txt) to check completion events and decode Zstandard data for archive processing.

WebSocket transport uses [coder/websocket](https://github.com/coder/websocket) under [ISC](licenses/coder-websocket-ISC.txt). WebSocket interoperability tests also use [gorilla/websocket](https://github.com/gorilla/websocket) under [BSD-2-Clause](licenses/gorilla-websocket-BSD.txt).

The interactive Codex resume test uses [creack/pty](https://github.com/creack/pty) under [MIT](licenses/creack-pty.txt).

The optional [AstrLink Guard model](https://huggingface.co/QuantumNous/astrlink-guard/tree/7216b6a3b897ef903d4b1ba367ae6fb95b0fa5e4) is published by QuantumNous under Apache-2.0. The model files are downloaded separately from this pinned revision.

Session recording uses [go-sqlite3](https://github.com/ncruces/go-sqlite3) under [MIT](licenses/go-sqlite3-MIT.txt), [go-sqlite3-wasm](https://github.com/ncruces/go-sqlite3-wasm) under [MIT-0](licenses/go-sqlite3-wasm-MIT-0.txt) with [SQLite](https://sqlite.org/copyright.html) in the public domain, and [julianday](https://github.com/ncruces/julianday) under [MIT](licenses/julianday-MIT.txt).
