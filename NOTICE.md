# Third-party notices

The portable AstrLink Guard CPU inference code in `internal/mask/guard` adapts the ONNX tensor reader, quantized BERT classifier, scalar kernels, SentencePiece tokenizer and BIO decoder from [Magpie](https://github.com/yetone/magpie/tree/609e483ffcad985a6da6674ba3574c87e0ca1489/internal/pii/guard), copyright 2026 yetone, under the [MIT license](licenses/magpie-MIT.txt). cpa-guard uses verified in-memory model assets, cancellable CPU inference and a standard-library tokenizer adaptation.

The optional [AstrLink Guard model](https://huggingface.co/QuantumNous/astrlink-guard/tree/7216b6a3b897ef903d4b1ba367ae6fb95b0fa5e4) is published by QuantumNous under Apache-2.0. The model files are downloaded separately from this pinned revision.
