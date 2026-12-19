package redact

import (
	"bytes"
	"net/http"
	"sync"
)

type engineState struct {
	values     map[string]string
	kinds      map[string]bool
	used       map[string]uint64
	clock      uint64
	key        []byte
	keyPath    string
	known      map[string][]knownValue
	bits       [1 << 14]uint64
	generation uint64
	scores     map[string]float64
	shapes     map[string]string
	sent       *sentState
	scrub      *memo
	kept       *keptState
}

type Engine struct{ state engineState }

var engineMu sync.Mutex

func NewEngine(key []byte) *Engine {
	return &Engine{state: engineState{
		values: map[string]string{}, kinds: map[string]bool{}, used: map[string]uint64{}, key: append([]byte(nil), key...),
		known: map[string][]knownValue{}, scores: map[string]float64{}, shapes: map[string]string{}, sent: new(sentState), scrub: new(memo), kept: new(keptState),
	}}
}

func captureState() engineState {
	return engineState{values: values, kinds: kinds, used: used, clock: clock, key: keyOf, keyPath: keyPath, known: known, bits: knownBits, generation: knownGen.Load(), scores: scores, shapes: shapes, sent: sentMemo, scrub: scrubMemo, kept: allowKept}
}

func applyState(s engineState) {
	values, kinds, used, clock, keyOf, keyPath = s.values, s.kinds, s.used, s.clock, s.key, s.keyPath
	known, knownBits = s.known, s.bits
	knownGen.Store(s.generation)
	scores, shapes, sentMemo, scrubMemo, allowKept = s.scores, s.shapes, s.sent, s.scrub, s.kept
}

func (e *Engine) run(fn func()) {
	engineMu.Lock()
	previous := captureState()
	applyState(e.state)
	defer func() { e.state = captureState(); applyState(previous); engineMu.Unlock() }()
	fn()
}

func (e *Engine) MaskJSON(body []byte, o Options) (out []byte, n int) {
	e.run(func() { out, n = MaskJSON(body, o) })
	return
}

func (e *Engine) RestoreJSON(body []byte) (out []byte) {
	e.run(func() { out = RestoreJSON(body) })
	return
}

func ModelTextsJSON(body []byte) []string {
	signed, args, defs := scan(body)
	var texts []string
	walk(body, func(path, key, s string) string {
		if !keepIn(path, key, s, args, defs) && !under(path, defs) && (signed == nil || !under(path, signed)) {
			texts = append(texts, s)
		}
		return s
	})
	var result []string
	withModel(Options{Secrets: true, Personal: true, Model: func(asked []string) [][]Found { result = asked; return nil }}, texts)
	return result
}

type outputFrame struct {
	data   []byte
	status int
	flush  bool
}
type bufferedOutput struct {
	header http.Header
	frames []outputFrame
}

func (w *bufferedOutput) Header() http.Header { return w.header }
func (w *bufferedOutput) WriteHeader(status int) {
	w.frames = append(w.frames, outputFrame{status: status})
}
func (w *bufferedOutput) Write(p []byte) (int, error) {
	w.frames = append(w.frames, outputFrame{data: bytes.Clone(p)})
	return len(p), nil
}
func (w *bufferedOutput) Flush() { w.frames = append(w.frames, outputFrame{flush: true}) }

type ScopedWriter struct {
	engine      *Engine
	writer      *Writer
	buffer      *bufferedOutput
	destination http.ResponseWriter
	bypass      bool
}

func (e *Engine) NewWriter(w http.ResponseWriter) *ScopedWriter {
	buffer := &bufferedOutput{header: w.Header().Clone()}
	return &ScopedWriter{engine: e, writer: NewWriter(buffer), buffer: buffer, destination: w}
}
func (w *ScopedWriter) emit() error {
	frames := w.buffer.frames
	w.buffer.frames = nil
	for _, frame := range frames {
		if frame.status != 0 {
			h := w.destination.Header()
			for key := range h {
				delete(h, key)
			}
			for key, values := range w.buffer.header {
				h[key] = append([]string(nil), values...)
			}
			w.destination.WriteHeader(frame.status)
		}
		if len(frame.data) > 0 {
			if _, err := w.destination.Write(frame.data); err != nil {
				return err
			}
		}
		if frame.flush {
			if err := http.NewResponseController(w.destination).Flush(); err != nil {
				return err
			}
		}
	}
	return nil
}
func (w *ScopedWriter) WriteHeader(status int) {
	w.engine.run(func() { w.writer.WriteHeader(status) })
	_ = w.emit()
}
func (w *ScopedWriter) heldBytes() []byte {
	var raw []byte
	if w.writer.pending != nil {
		raw = append(raw, w.writer.pending.full...)
	}
	return append(raw, w.writer.buf.Bytes()...)
}

func (w *ScopedWriter) transform(fn func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	w.engine.run(fn)
	return false
}

func (w *ScopedWriter) fallback(raw []byte) error {
	w.buffer.frames = nil
	w.bypass = true
	w.writer.pending = nil
	w.writer.buf.Reset()
	_, err := w.destination.Write(raw)
	return err
}

func (w *ScopedWriter) Bypass() error {
	if w.bypass {
		return nil
	}
	return w.fallback(w.heldBytes())
}

func (w *ScopedWriter) Write(p []byte) (n int, err error) {
	if w.bypass {
		return w.destination.Write(p)
	}
	raw := w.heldBytes()
	if w.transform(func() { n, err = w.writer.Write(p) }) {
		return len(p), w.fallback(append(raw, p...))
	}
	if err == nil {
		err = w.emit()
	}
	return
}
func (w *ScopedWriter) Restored() bool {
	if len(w.writer.Put()) == 0 {
		return false
	}
	clear(w.writer.Put())
	return true
}
func (w *ScopedWriter) Finish() error {
	if w.bypass {
		return nil
	}
	raw := w.heldBytes()
	if w.transform(w.writer.Finish) {
		return w.fallback(raw)
	}
	return w.emit()
}
func (w *ScopedWriter) Flush() {
	if w.bypass {
		if f, ok := w.destination.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	w.engine.run(w.writer.Flush)
	_ = w.emit()
}
